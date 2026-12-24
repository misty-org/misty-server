package app

import (
	"net/http"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func totpCode(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestTurningOnASecondFactorSignsOutTheOtherSessions(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	phone := signInWithKey(t, s, ana)
	var started struct {
		Secret string `json:"secret"`
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor", map[string]string{"password": apitest.Password}).Want(http.StatusOK).Decode(&started)
	now := time.Now()
	confirmed := ana.Do(http.MethodPost, "/v1/me/second-factor/confirm", map[string]string{"code": totpCode(t, started.Secret, now)}).
		Want(http.StatusOK).Map()
	if confirmed["signed_out"] != float64(1) {
		t.Fatalf("confirm = %v", confirmed)
	}
	phone.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)

	laptop := s.Anonymous()
	asked := laptop.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}, desktopTransport).
		Want(http.StatusUnauthorized).Map()
	challenge, _ := asked["challenge"].(string)
	if asked["code"] != "second_factor_required" || challenge == "" {
		t.Fatalf("sign-in = %v", asked)
	}
	answer := map[string]string{"challenge": challenge, "code": totpCode(t, started.Secret, now.Add(30*time.Second))}
	s.Anonymous().Do(http.MethodPost, "/v1/auth/second-factor", answer, desktopTransport).Want(http.StatusUnauthorized)
	signedIn := laptop.Do(http.MethodPost, "/v1/auth/second-factor", answer, desktopTransport).Want(http.StatusOK)
	laptop.Token = signedIn.Header().Get("X-Misty-Access-Token")
	var listed struct {
		Sessions []db.AccountSession `json:"sessions"`
	}
	laptop.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&listed)
	for _, session := range listed.Sessions {
		if session.Current && !session.SecondFactor {
			t.Fatalf("the session that passed the second factor is not marked: %#v", session)
		}
	}
}

func TestRegeneratingBackupCodesReplacesTheOldOnes(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/v1/me/second-factor/backup-codes", map[string]string{"code": "000000"}).Want(http.StatusConflict)
	var started struct {
		Secret string `json:"secret"`
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor", map[string]string{"password": apitest.Password}).Want(http.StatusOK).Decode(&started)
	now := time.Now()
	var first struct {
		BackupCodes []string `json:"backup_codes"`
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/confirm", map[string]string{"code": totpCode(t, started.Secret, now)}).
		Want(http.StatusOK).Decode(&first)
	if len(first.BackupCodes) != 10 {
		t.Fatalf("backup codes = %v", first.BackupCodes)
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/backup-codes", map[string]string{"code": "123456"}).Want(http.StatusBadRequest)
	var second struct {
		BackupCodes []string `json:"backup_codes"`
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/backup-codes", map[string]string{"code": totpCode(t, started.Secret, now.Add(30*time.Second))}).
		Want(http.StatusOK).Decode(&second)
	if len(second.BackupCodes) != 10 || second.BackupCodes[0] == first.BackupCodes[0] {
		t.Fatalf("regenerated codes = %v", second.BackupCodes)
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/backup-codes", map[string]string{"code": first.BackupCodes[0]}).Want(http.StatusBadRequest)
	var third struct {
		BackupCodes []string `json:"backup_codes"`
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/backup-codes", map[string]string{"code": second.BackupCodes[0]}).
		Want(http.StatusOK).Decode(&third)
	if len(third.BackupCodes) != 10 {
		t.Fatalf("codes after a backup code = %v", third.BackupCodes)
	}
	ana.Do(http.MethodDelete, "/v1/me/second-factor", map[string]string{"code": second.BackupCodes[1], "password": apitest.Password}).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, "/v1/me/second-factor", map[string]string{"code": third.BackupCodes[0], "password": apitest.Password}).Want(http.StatusNoContent)
}
