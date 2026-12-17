package db

import (
	"strings"
	"testing"
)

func TestGuestFileTextLimits(t *testing.T) {
	valid := []GuestCommentFile{{"One.txt", "One\n"}, {"two.md", "<img>"}, {"Report (3).CSV", "猫,数\r\n"}, {"four.json", "{}"}}
	if !validGuestFiles(valid) || !validGuestFiles([]GuestCommentFile{{"limit.txt", strings.Repeat("a", 16<<10)}}) {
		t.Fatal("valid UTF-8 files")
	}
	for i, files := range [][]GuestCommentFile{
		{}, append(valid, GuestCommentFile{"fifth.md", "five"}), {{"private.pdf", "text"}},
		{{"../notes.md", "ok"}}, {{"a..b.csv", "bad"}}, {{"ab\\cd.md", "bad"}}, {{"\u212A.md", "bad"}},
		{{"spoof\u202e.txt", "x"}}, {{"abc.txt", "\x00"}}, {{"x.json", "abc\u2066def"}},
		{{"one.txt", "a"}, {"ONE.TXT", "b"}}, {{"a.md", "  "}},
		{{"a.csv", strings.Repeat("猫", 5500)}}, {{"one.txt", strings.Repeat("a", 16<<10)}, {"two.md", "a"}},
		{{"conf.md", "api_key = sample"}}, {{"credentials.txt", "Bearer abcdefghijkl"}},
	} {
		if validGuestFiles(files) {
			t.Errorf("accepted invalid attachment case %d", i)
		}
	}
}
