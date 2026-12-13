package security

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestAtRestBindsEachValueToItsRow(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	data, err := NewAtRest(key)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"text":"ship the release notes"}`)
	sealed, err := data.Seal("space_agent_messages", "body", "agent_message_1", plain)
	if err != nil || bytes.Contains(sealed, plain) || len(sealed) != len(plain)+AtRestOverhead {
		t.Fatalf("Seal() = %x, %v", sealed, err)
	}
	if sealed[0] != 1 || sealed[1] != 1 {
		t.Fatalf("envelope header = %x", sealed[:2])
	}
	opened, err := data.Open("space_agent_messages", "body", "agent_message_1", sealed)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("Open() = %q, %v", opened, err)
	}
	again, _ := data.Seal("space_agent_messages", "body", "agent_message_1", plain)
	if bytes.Equal(again, sealed) {
		t.Fatal("two seals of one value share a nonce")
	}
	for name, open := range map[string]func() ([]byte, error){
		"another row":    func() ([]byte, error) { return data.Open("space_agent_messages", "body", "agent_message_2", sealed) },
		"another column": func() ([]byte, error) { return data.Open("space_agent_messages", "state", "agent_message_1", sealed) },
		"another table":  func() ([]byte, error) { return data.Open("space_agent_queue", "body", "agent_message_1", sealed) },
		"a cut value": func() ([]byte, error) {
			return data.Open("space_agent_messages", "body", "agent_message_1", sealed[:10])
		},
		"another format": func() ([]byte, error) {
			changed := append([]byte{}, sealed...)
			changed[0] = 2
			return data.Open("space_agent_messages", "body", "agent_message_1", changed)
		},
		"an unknown key": func() ([]byte, error) {
			changed := append([]byte{}, sealed...)
			changed[1] = 9
			return data.Open("space_agent_messages", "body", "agent_message_1", changed)
		},
		"a changed byte": func() ([]byte, error) {
			changed := append([]byte{}, sealed...)
			changed[len(changed)-1] ^= 1
			return data.Open("space_agent_messages", "body", "agent_message_1", changed)
		},
	} {
		if _, err := open(); !errors.Is(err, ErrSealed) {
			t.Fatalf("%s opened: %v", name, err)
		}
	}
	other, _ := NewAtRest(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open("space_agent_messages", "body", "agent_message_1", sealed); !errors.Is(err, ErrSealed) {
		t.Fatalf("another key opened the value: %v", err)
	}
	totp, _ := NewSealer(key, "misty totp v1")
	if _, err := totp.Open(sealed[2:], []byte("misty/space_agent_messages/body/agent_message_1")); err == nil {
		t.Fatal("the data key is the TOTP key")
	}
	if _, err := NewAtRest([]byte("short")); err == nil {
		t.Fatal("a short key was accepted")
	}
}

func TestAtRestSealsEmptyAndLargeValues(t *testing.T) {
	data, _ := NewAtRest(bytes.Repeat([]byte{1}, 32))
	for _, plain := range [][]byte{{}, bytes.Repeat([]byte("x"), 4<<20)} {
		sealed, err := data.Seal("t", "c", "r", plain)
		if err != nil {
			t.Fatal(err)
		}
		opened, err := data.Open("t", "c", "r", sealed)
		if err != nil || !bytes.Equal(opened, plain) {
			t.Fatalf("round trip of %d bytes failed: %v", len(plain), err)
		}
	}
}

func TestParseEncryptionKeyTakesEveryStoredForm(t *testing.T) {
	raw := bytes.Repeat([]byte{5}, 32)
	for _, value := range []string{base64.StdEncoding.EncodeToString(raw), strings.Repeat("05", 32), string(bytes.Repeat([]byte("k"), 32))} {
		if key, err := ParseEncryptionKey(" " + value + " "); err != nil || len(key) != 32 {
			t.Fatalf("ParseEncryptionKey(%q) = %x, %v", value, key, err)
		}
	}
	for _, value := range []string{"", "short", strings.Repeat("0", 63)} {
		if _, err := ParseEncryptionKey(value); err == nil {
			t.Fatalf("ParseEncryptionKey(%q) accepted", value)
		}
	}
}
