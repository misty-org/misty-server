package storage

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type grant struct {
	Method   string `json:"m"`
	Key      string `json:"k"`
	Expires  int64  `json:"e"`
	Size     int64  `json:"s,omitempty"`
	SHA256   string `json:"h,omitempty"`
	MIME     string `json:"t,omitempty"`
	Filename string `json:"f,omitempty"`
}

func startWithBlobKey(t *testing.T) (*apitest.Server, []byte) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISTY_BLOB_SIGNING_KEY", base64.StdEncoding.EncodeToString(key))
	return apitest.Start(t), key
}

func signGrant(t *testing.T, key []byte, g grant) string {
	t.Helper()
	raw, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func grantOf(t *testing.T, blobPath string) grant {
	t.Helper()
	token := blobPath[strings.LastIndex(blobPath, "/")+1:]
	payload, _, _ := strings.Cut(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	var g grant
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func tamper(token string) string {
	payload, signature, _ := strings.Cut(token, ".")
	flipped := []byte(signature)
	if flipped[0] == 'A' {
		flipped[0] = 'B'
	} else {
		flipped[0] = 'A'
	}
	return payload + "." + string(flipped)
}

func corruptStoredObject(t *testing.T, objectKey string, content []byte) {
	t.Helper()
	path := filepath.Join(os.Getenv("MISTY_BLOB_DIR"), filepath.FromSlash(objectKey))
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func removeStoredObject(t *testing.T, objectKey string) {
	t.Helper()
	path := filepath.Join(os.Getenv("MISTY_BLOB_DIR"), filepath.FromSlash(objectKey))
	for _, name := range []string{path, path + ".meta"} {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}
