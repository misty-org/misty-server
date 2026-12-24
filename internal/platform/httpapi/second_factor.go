package api

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	totpPeriod      = 30
	backupCodeCount = 10
	totpIssuer      = "Misty"
)

func secondFactorSealer() (*security.Sealer, error) {
	key, err := parseSpaceEncryptionKey(config.Getenv("SPACE_LINK_ENCRYPTION_KEY"))
	if err != nil {
		return nil, err
	}
	return security.NewSealer(key, "misty totp v1")
}

func hashBackupCode(code string) string {
	return db.HashBackupCode(code)
}

func newBackupCodes() ([]string, []string, error) {
	codes, hashes := make([]string, 0, backupCodeCount), make([]string, 0, backupCodeCount)
	for range backupCodeCount {
		raw := make([]byte, 10)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, err
		}
		code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)[:16]
		codes = append(codes, code[:4]+"-"+code[4:8]+"-"+code[8:12]+"-"+code[12:])
		hashes = append(hashes, hashBackupCode(code))
	}
	return codes, hashes, nil
}

func checkTOTP(database *db.Database, r *http.Request, userID, code string, confirm bool, backups []string) (bool, error) {
	state, found, err := database.SecondFactor(r.Context(), userID)
	if err != nil || !found {
		return false, err
	}
	sealer, err := secondFactorSealer()
	if err != nil {
		return false, err
	}
	secret, err := sealer.Open(state.Sealed, []byte(userID))
	if err != nil {
		return false, err
	}
	code = strings.TrimSpace(code)
	now := time.Now()
	for _, offset := range []int64{0, -1, 1} {
		at := now.Add(time.Duration(offset*totpPeriod) * time.Second)
		step := at.Unix() / totpPeriod
		if step <= state.LastStep {
			continue
		}
		if ok, _ := totp.ValidateCustom(code, string(secret), at, totp.ValidateOpts{Period: totpPeriod, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}); ok {
			if err := database.UseSecondFactorStep(r.Context(), userID, step, confirm, backups); err != nil {
				if errors.Is(err, db.ErrSecondFactorChallenge) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		}
	}
	return false, nil
}

func StartSecondFactor(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Password              string `json:"password"`
			ReauthenticationToken string `json:"reauthentication_token"`
		}
		if err := decodeOptionalJSON(w, r, &body, 1024); err != nil {
			return
		}
		valid, err := database.VerifyAccountReauthentication(r.Context(), userID, body.Password, body.ReauthenticationToken)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !valid {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "account_reauthentication_failed"})
			return
		}
		user, err := database.GetUserByID(userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		key, err := totp.Generate(totp.GenerateOpts{Issuer: totpIssuer, AccountName: user.Username, Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		sealer, err := secondFactorSealer()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		sealed, err := sealer.Seal([]byte(key.Secret()), []byte(userID))
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := database.StartSecondFactor(r.Context(), userID, sealed); err != nil {
			if errors.Is(err, db.ErrSpaceConflict) {
				writeJSON(w, http.StatusConflict, map[string]string{"code": "second_factor_on"})
				return
			}
			writeSpaceError(w, err)
			return
		}
		if err := database.NotifySecondFactorChanged(r.Context(), userID); err != nil {
			log.Printf("second factor notice for %s: %v", userID, err)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"secret": key.Secret(), "uri": key.URL()})
	}
}

func ConfirmSecondFactor(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := decodeOptionalJSON(w, r, &body, 1024); err != nil {
			return
		}
		codes, hashes, err := newBackupCodes()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		good, err := checkTOTP(database, r, userID, body.Code, true, hashes)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !good {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "wrong_code"})
			return
		}
		ended, err := database.MarkSessionSecondFactor(r.Context(), userID, currentSessionHash(r))
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		revokeEnded(ended)
		if err := database.NotifySecondFactorChanged(r.Context(), userID); err != nil {
			log.Printf("second factor notice for %s: %v", userID, err)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"backup_codes": codes, "signed_out": len(ended)})
	}
}

func RemoveSecondFactor(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Code                  string `json:"code"`
			Password              string `json:"password"`
			ReauthenticationToken string `json:"reauthentication_token"`
		}
		if err := decodeOptionalJSON(w, r, &body, 1024); err != nil {
			return
		}
		valid, err := database.VerifyAccountReauthentication(r.Context(), userID, body.Password, body.ReauthenticationToken)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !valid {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "account_reauthentication_failed"})
			return
		}
		good, err := checkTOTP(database, r, userID, body.Code, false, nil)
		if err == nil && !good {
			good, err = database.UseBackupCode(r.Context(), userID, hashBackupCode(body.Code))
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !good {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "wrong_code"})
			return
		}
		if err := database.RemoveSecondFactor(r.Context(), userID); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := database.NotifySecondFactorChanged(r.Context(), userID); err != nil {
			log.Printf("second factor notice for %s: %v", userID, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RegenerateBackupCodes(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Code string `json:"code"`
		}
		if err := decodeOptionalJSON(w, r, &body, 1024); err != nil {
			return
		}
		state, found, err := database.SecondFactor(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !found || !state.Confirmed {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "second_factor_off"})
			return
		}
		codes, hashes, err := newBackupCodes()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		good, err := checkTOTP(database, r, userID, body.Code, false, hashes)
		if err == nil && !good {
			good, err = database.UseBackupCode(r.Context(), userID, hashBackupCode(body.Code))
			if err == nil && good {
				err = database.ReplaceBackupCodes(r.Context(), userID, hashes)
			}
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !good {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "wrong_code"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"backup_codes": codes})
	}
}

func requireSecondFactorChallenge(w http.ResponseWriter, r *http.Request, database *db.Database, userID, jkt string) (bool, error) {
	state, found, err := database.SecondFactor(r.Context(), userID)
	if err != nil || !found || !state.Confirmed {
		return false, err
	}
	token, err := security.GenerateSecureToken()
	if err != nil {
		return false, err
	}
	if err := database.CreateSecondFactorChallenge(r.Context(), security.HashToken(token), userID, jkt); err != nil {
		return false, err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "second_factor_required", "challenge": token})
	return true, nil
}

func AnswerSecondFactor(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Challenge string `json:"challenge"`
			Code      string `json:"code"`
		}
		if err := decodeOptionalJSON(w, r, &body, 2048); err != nil {
			return
		}
		proof, ok := signInProof(w, r)
		if !ok {
			return
		}
		idHash := security.HashToken(strings.TrimSpace(body.Challenge))
		userID, jkt, err := database.TakeSecondFactorChallenge(r.Context(), idHash)
		if err != nil || jkt != proof.JKT {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "second_factor_expired"})
			return
		}
		good, err := checkTOTP(database, r, userID, body.Code, false, nil)
		if err == nil && !good {
			good, err = database.UseBackupCode(r.Context(), userID, hashBackupCode(body.Code))
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !good {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "wrong_code"})
			return
		}
		if err := database.FinishSecondFactorChallenge(r.Context(), idHash); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		user, err := database.GetUserByID(userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeVerifiedSession(w, r, database, user, http.StatusOK, nil, signInBinding{jkt: jkt, secondFactor: true})
	}
}
