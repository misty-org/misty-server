package security_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/misty-org/misty-server/internal/platform/security"
)

const rfc9449Proof = "eyJ0eXAiOiJkcG9wK2p3dCIsImFsZyI6IkVTMjU2IiwiandrIjp7Imt0eSI6IkVDIiwieCI6Imw4dEZyaHgtMzR0VjNoUklDUkRZOXpDa0RscEJoRjQyVVFVZldWQVdCRnMiLCJ5IjoiOVZFNGpmX09rX282NHpiVFRsY3VOSmFqSG10NnY5VERWclUwQ2R2R1JEQSIsImNydiI6IlAtMjU2In19" +
	".eyJqdGkiOiItQndDM0VTYzZhY2MybFRjIiwiaHRtIjoiUE9TVCIsImh0dSI6Imh0dHBzOi8vc2VydmVyLmV4YW1wbGUuY29tL3Rva2VuIiwiaWF0IjoxNTYyMjYyNjE2fQ" +
	".2-GxA6T8lP4vfrg8v-FdWP0A0zdrj8igiMLvqRMUvwnQg4PtFLbdLXiOSsX0x7NVY-FNyJK70nfbV37xRZT3Lg"

func TestDPoPParsesTheRFC9449Example(t *testing.T) {
	proof, key, err := security.ParseDPoPProof(rfc9449Proof)
	if err != nil {
		t.Fatal(err)
	}
	if proof.JTI != "-BwC3ESc6acc2lTc" || proof.HTM != "POST" || proof.HTU != "https://server.example.com/token" ||
		proof.IssuedAt.Unix() != 1562262616 {
		t.Fatalf("proof = %#v", proof)
	}
	if proof.JKT != "0ZcOCORZNYy-DWpqq30jZyJGHTN0d2HglBV3uiguA4I" || security.Thumbprint(key) != proof.JKT {
		t.Fatalf("thumbprint = %q", proof.JKT)
	}
	at := time.Unix(1562262616, 0)
	if _, err := security.VerifyDPoP(rfc9449Proof, "POST", "https://server.example.com/token?x=1", "", at, nil, nil); err != nil {
		t.Fatalf("the example did not verify: %v", err)
	}
}

type proofSigner struct{ key *ecdsa.PrivateKey }

func newProofSigner(t *testing.T) proofSigner {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return proofSigner{key: key}
}

func (s proofSigner) sign(t *testing.T, claims jwt.MapClaims, header map[string]any) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["typ"] = "dpop+jwt"
	token.Header["jwk"] = security.PublicJWK(&s.key.PublicKey)
	for name, value := range header {
		token.Header[name] = value
	}
	raw, err := token.SignedString(s.key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func proofClaims(jti string, at time.Time) jwt.MapClaims {
	return jwt.MapClaims{"jti": jti, "htm": "GET", "htu": "https://api.misty.test/v1/me", "iat": at.Unix()}
}

const proofURL = "https://api.misty.test/v1/me"

func TestDPoPProofChecks(t *testing.T) {
	now := time.Now()
	signer := newProofSigner(t)
	nonces := security.NewNonceSource([]byte(strings.Repeat("k", 32)))
	replay := security.NewReplayCache(1024)
	verify := func(raw, token string) error {
		_, err := security.VerifyDPoP(raw, "GET", proofURL, token, now, nonces, replay)
		return err
	}
	good := signer.sign(t, proofClaims("jti-good-0000000001", now), nil)
	proof, err := security.VerifyDPoP(good, "GET", proofURL, "", now, nonces, replay)
	if err != nil || proof.JKT != security.Thumbprint(&signer.key.PublicKey) || !security.ValidThumbprint(proof.JKT) {
		t.Fatalf("a good proof was refused: %v", err)
	}
	if security.DPoPErrorCode(verify(good, "")) != security.DPoPInvalidProof {
		t.Fatal("a replayed proof was accepted")
	}
	withToken := proofClaims("jti-token-000000001", now)
	withToken["ath"] = security.AccessTokenHash("access-token")
	if err := verify(signer.sign(t, withToken, nil), "access-token"); err != nil {
		t.Fatalf("a proof for its token was refused: %v", err)
	}
	withToken["jti"] = "jti-token-000000002"
	if security.DPoPErrorCode(verify(signer.sign(t, withToken, nil), "another-token")) != security.DPoPInvalidProof {
		t.Fatal("a proof for another token was accepted")
	}
	cases := map[string]string{}
	method := proofClaims("jti-method-00000001", now)
	method["htm"] = "POST"
	cases["another method"] = signer.sign(t, method, nil)
	address := proofClaims("jti-address-0000001", now)
	address["htu"] = "https://api.misty.test/v1/me/sessions"
	cases["another address"] = signer.sign(t, address, nil)
	host := proofClaims("jti-host-0000000001", now)
	host["htu"] = "https://evil.test/v1/me"
	cases["another host"] = signer.sign(t, host, nil)
	short := proofClaims("short", now)
	cases["a short jti"] = signer.sign(t, short, nil)
	cases["another type"] = signer.sign(t, proofClaims("jti-type-0000000001", now), map[string]any{"typ": "JWT"})
	private := security.PublicJWK(&signer.key.PublicKey)
	withPrivate := map[string]any{"kty": private["kty"], "crv": private["crv"], "x": private["x"], "y": private["y"], "d": "secret"}
	cases["a private key"] = signer.sign(t, proofClaims("jti-private-0000001", now), map[string]any{"jwk": withPrivate})
	other := newProofSigner(t)
	cases["a key that did not sign"] = signer.sign(t, proofClaims("jti-other-000000001", now), map[string]any{"jwk": security.PublicJWK(&other.key.PublicKey)})
	hmac := jwt.NewWithClaims(jwt.SigningMethodHS256, proofClaims("jti-hmac-0000000001", now))
	hmac.Header["typ"] = "dpop+jwt"
	hmac.Header["jwk"] = security.PublicJWK(&signer.key.PublicKey)
	cases["HS256"], _ = hmac.SignedString([]byte(strings.Repeat("k", 32)))
	cases["garbage"] = "not.a.proof"
	for name, raw := range cases {
		if security.DPoPErrorCode(verify(raw, "")) != security.DPoPInvalidProof {
			t.Fatalf("%s was accepted", name)
		}
	}
	stale := signer.sign(t, proofClaims("jti-stale-000000001", now.Add(-2*time.Minute)), nil)
	if security.DPoPErrorCode(verify(stale, "")) != security.DPoPUseNonce {
		t.Fatal("a stale proof did not ask for a nonce")
	}
	future := signer.sign(t, proofClaims("jti-future-00000001", now.Add(2*time.Minute)), nil)
	if security.DPoPErrorCode(verify(future, "")) != security.DPoPUseNonce {
		t.Fatal("a proof from the future did not ask for a nonce")
	}
	nonced := proofClaims("jti-nonce-000000001", now.Add(-time.Hour))
	nonced["nonce"] = nonces.Current(now)
	if err := verify(signer.sign(t, nonced, nil), ""); err != nil {
		t.Fatalf("a skewed clock with a fresh nonce was refused: %v", err)
	}
	expired := proofClaims("jti-expired-0000001", now)
	expired["nonce"] = nonces.Current(now.Add(-11 * time.Minute))
	if security.DPoPErrorCode(verify(signer.sign(t, expired, nil), "")) != security.DPoPUseNonce {
		t.Fatal("an old nonce was accepted")
	}
}

func TestDPoPNonceWindows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	nonces := security.NewNonceSource([]byte(strings.Repeat("n", 32)))
	if !nonces.Valid(nonces.Current(now), now) || !nonces.Valid(nonces.Current(now.Add(-5*time.Minute)), now) {
		t.Fatal("the current or previous window was refused")
	}
	if nonces.Valid(nonces.Current(now.Add(-10*time.Minute)), now) || nonces.Valid(nonces.Current(now.Add(5*time.Minute)), now) {
		t.Fatal("an old or future window was accepted")
	}
	other := security.NewNonceSource([]byte(strings.Repeat("o", 32)))
	if nonces.Valid(other.Current(now), now) || nonces.Valid("garbage", now) {
		t.Fatal("another server's nonce was accepted")
	}
}

func TestDPoPReplayCacheAsksForANonceWhenFull(t *testing.T) {
	now := time.Now()
	signer := newProofSigner(t)
	replay := security.NewReplayCache(64)
	full := false
	for index := 0; index < 200 && !full; index++ {
		raw := signer.sign(t, proofClaims(fmt.Sprintf("jti-full-%08d", index), now), nil)
		_, err := security.VerifyDPoP(raw, "GET", proofURL, "", now, nil, replay)
		full = security.DPoPErrorCode(err) == security.DPoPUseNonce
	}
	if !full {
		t.Fatal("a full replay cache kept accepting proofs")
	}
}
