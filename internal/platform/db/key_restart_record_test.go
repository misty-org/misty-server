package db

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestKeyRestartRecordMatchesTheAppsEncoding(t *testing.T) {
	want := "0000001c6d697374792e70726f6a6563742d6b65792d726573746172742e7631000000057573725f610000000570726a5f61000000056465765f61000000200707070707070707070707070707070707070707070707070707070707070707000000000000000100000000000000040000000000000003"
	got := KeyRestartRecord("usr_a", "prj_a", "dev_a", bytes.Repeat([]byte{7}, 32), 1, 4, 3)
	if hex.EncodeToString(got) != want {
		t.Fatalf("KeyRestartRecord() = %x", got)
	}
}
