package main

import (
	"errors"
	"path/filepath"
)

const operatorTokenDir = "/run/misty/operator-token"

func publishOperatorToken(store *Store) error {
	token := store.Get("MISTY_OPERATOR_TOKEN")
	if token == "" {
		return errors.New("the operator token isn't made yet")
	}
	return writeAtomic(filepath.Join(operatorTokenDir, "token"), []byte(token+"\n"))
}
