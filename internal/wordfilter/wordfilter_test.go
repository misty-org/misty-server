package wordfilter_test

import (
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/wordfilter"
)

func TestRefusesListedText(t *testing.T) {
	for _, text := range []string{
		"nigger", "NIGGERS!", "you niiiggger", "n1gg3r", "n i g g e r", "n.i.g.g.e.r", "nig\u200bger", "ñîggér", "ｎｉｇｇｅｒ",
		"xx_nigger_xx", "bigniggas", "faggot", "f@gg0t", "a bunch of tr4nnies",
		"child porn", "selling childporn", "kid-nudes", "underage sex", "sex with a child", "sex with my little kids",
		"I'll kill you", "I’m going to kill you.", "i will fucking murder you", "im gonna rape u",
		"I will kill your family", "I'm going to shoot up the school", "gas the jews", "kill all muslims",
	} {
		if wordfilter.Allows(text) {
			t.Errorf("Allows(%q) = true, want false", text)
		}
	}
}

func TestAllowsOrdinaryText(t *testing.T) {
	for _, text := range []string{
		"", "hello", "this fucking build is shit", "damn it, you asshole", "she sniggered at the niggardly offer",
		"Niger and Nigeria share a border", "the bassoon is a Fagott in German", "a chink in the armour", "spic and span",
		"dragheads", "Kike scored twice", "pero negro", "kill the server process", "I will kill your process if it hangs",
		"kill -9 1234", "kill all jobs", "I'm going to shoot you an email", "the kids love this", "child process exited",
		"minor fixes", "adult content is blocked for children", "Scunthorpe", "I will be there", "a b c d e",
		"we are going to murder this deadline", "日本語のメッセージ", "Привет, как дела", "🎉🎉", "'''", "bomb disposal",
		"commit 4f1099e7a5d3 on main",
	} {
		if !wordfilter.Allows(text) {
			t.Errorf("Allows(%q) = false, want true", text)
		}
	}
}

func TestLongTextStaysFast(t *testing.T) {
	if !wordfilter.Allows(strings.Repeat("a b n i g ordinary words, ", 20000)) {
		t.Fatal("refused ordinary text")
	}
}
