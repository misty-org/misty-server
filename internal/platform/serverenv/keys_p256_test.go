package serverenv

import (
	"crypto/elliptic"
	"errors"
	"math/big"
	"testing"
)

func TestPushVAPIDKeyIsAP256ScalarBelowTheOrder(t *testing.T) {
	key, ok := Lookup("MISTY_PUSH_VAPID_KEY")
	if !ok || key.Format != P256 || key.Scope != FromAPISecret {
		t.Fatalf("MISTY_PUSH_VAPID_KEY is %+v", key)
	}
	source, err := key.Source(testRoot())
	if err != nil {
		t.Fatal(err)
	}
	for version := 1; version <= 3; version++ {
		value, err := key.Value(source, version)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := P256PrivateKey(value)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := parsed.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		scalar := new(big.Int).SetBytes(raw)
		if scalar.Sign() <= 0 || scalar.Cmp(elliptic.P256().Params().N) >= 0 {
			t.Fatalf("version %d scalar out of range", version)
		}
		again, _ := key.Value(source, version)
		if again != value {
			t.Fatal("the VAPID key is not stable")
		}
	}
}

func TestP256RefusesScalarsOutsideOneToNMinusOne(t *testing.T) {
	order := elliptic.P256().Params().N
	for name, scalar := range map[string]*big.Int{
		"zero":  big.NewInt(0),
		"n":     order,
		"n+1":   new(big.Int).Add(order, big.NewInt(1)),
		"2^256": new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)),
	} {
		raw := scalar.FillBytes(make([]byte, 32))
		if _, err := Encode(P256, raw); !errors.Is(err, errScalarOutOfRange) {
			t.Errorf("%s was taken: %v", name, err)
		}
	}
	below := new(big.Int).Sub(order, big.NewInt(1)).FillBytes(make([]byte, 32))
	if _, err := Encode(P256, below); err != nil {
		t.Fatalf("n-1 was refused: %v", err)
	}
	if _, err := Encode(P256, make([]byte, 31)); err == nil {
		t.Fatal("a short scalar was taken")
	}
}

func TestPushSigningKeyIsEd25519(t *testing.T) {
	key, ok := Lookup("MISTY_PUSH_SIGNING_KEY")
	if !ok || key.Format != Ed25519 || key.Scope != FromAPISecret || key.Previous != "" {
		t.Fatalf("MISTY_PUSH_SIGNING_KEY is %+v", key)
	}
	source, _ := key.Source(testRoot())
	value, err := key.Value(source, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Ed25519PrivateKey(value); err != nil {
		t.Fatal(err)
	}
	if _, err := P256PrivateKey(value); err == nil {
		t.Fatal("an Ed25519 key read as P-256")
	}
}
