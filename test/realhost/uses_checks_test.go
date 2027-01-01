package realhost

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// What the groups of TestEveryTool look at after a call.

// says checks that a tool that reads tells what is there.
func says(words ...string) check {
	return func(s *scene, got called) string {
		for _, word := range words {
			if !strings.Contains(got.Text, s.fill(word)) {
				return "it doesn't say " + s.fill(word)
			}
		}
		return ""
	}
}

func silent(words ...string) check {
	return func(s *scene, got called) string {
		for _, word := range words {
			if strings.Contains(got.Text, s.fill(word)) {
				return "it still says " + s.fill(word)
			}
		}
		return ""
	}
}

// row checks one value in the server's database. $1 is the Space, and later ones are texts that can name things.
func row(want, query string, more ...string) check {
	return func(s *scene, _ called) string {
		in := []any{s.space}
		for _, one := range more {
			in = append(in, s.fill(one))
		}
		if !strings.Contains(query, "$1") {
			in = in[1:]
		}
		if got := s.one(query, in...); got != s.fill(want) {
			return "the database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// owns checks a row of the person's own. $1 is the person.
func owns(want, query string, more ...string) check {
	return func(s *scene, _ called) string {
		in := []any{s.person.ID}
		for _, one := range more {
			in = append(in, s.fill(one))
		}
		if got := s.one(query, in...); got != s.fill(want) {
			return "the database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// mateSees checks what the second person gets from the server, signed in as themself.
func mateSees(path string, words ...string) check {
	return func(s *scene, _ called) string {
		answer := s.mate.Do(http.MethodGet, "/v1"+s.fill(path), nil)
		if answer.Code != http.StatusOK {
			return "the second person gets " + http.StatusText(answer.Code) + " for " + path
		}
		for _, word := range words {
			if !strings.Contains(answer.Body.String(), s.fill(word)) {
				return "the second person doesn't see " + s.fill(word) + " in " + tail(answer.Body.String(), 900)
			}
		}
		return ""
	}
}

func mateCant(path string, words ...string) check {
	return func(s *scene, _ called) string {
		answer := s.mate.Do(http.MethodGet, "/v1"+s.fill(path), nil)
		if len(words) == 0 && answer.Code < 300 {
			return "the second person can open what is private"
		}
		for _, word := range words {
			if strings.Contains(answer.Body.String(), s.fill(word)) {
				return "the second person sees " + s.fill(word)
			}
		}
		return ""
	}
}

// at is a path in the agent's folder, unless it starts at the top.
func (s *scene) at(path string) string {
	path = s.fill(path)
	if filepath.IsAbs(path) {
		return path
	}
	if s.has("folder") {
		return filepath.Join(s.ids["folder"], path)
	}
	return filepath.Join(s.chat.folder, path)
}

func fileHas(path, want string) check {
	return func(s *scene, _ called) string {
		raw, err := os.ReadFile(s.at(path))
		if err != nil {
			return err.Error()
		}
		if string(raw) != s.fill(want) {
			return "the file holds " + tail(string(raw), 300)
		}
		return ""
	}
}

func there(paths ...string) check {
	return func(s *scene, _ called) string {
		for _, path := range paths {
			if _, err := os.Stat(s.at(path)); err != nil {
				return err.Error()
			}
		}
		return ""
	}
}

func gone(path string) check {
	return func(s *scene, _ called) string {
		if _, err := os.Stat(s.at(path)); err == nil {
			return path + " is still there"
		}
		return ""
	}
}

// gitSays checks what Git itself says in the project, or in its remote when that is named first.
func gitSays(want string, command ...string) check {
	return func(s *scene, _ called) string {
		folder := s.project.folder
		if command[0] == "remote:" {
			folder, command = s.project.remote, command[1:]
		}
		out, err := exec.Command("git", append([]string{"-C", folder}, command...)...).CombinedOutput()
		if want == "" && strings.TrimSpace(string(out)) != "" || want != "" && !strings.Contains(string(out), s.fill(want)) {
			return "Git says " + tail(string(out), 400) + " " + str(err)
		}
		return ""
	}
}

// forgeGot checks what reached GitHub's program, which is a stand-in that writes it down.
func forgeGot(words string) check {
	return func(s *scene, _ called) string {
		raw, _ := os.ReadFile(s.project.asked)
		if !strings.Contains(string(raw), s.fill(words)) {
			return "GitHub's program was told " + tail(string(raw), 500)
		}
		return ""
	}
}

// holds checks the newest version of a Library file, as the person downloads it.
func holds(id string, words ...string) check {
	return func(s *scene, _ called) string {
		text := s.contentIn(s.space, s.fill(id))
		for _, word := range words {
			if !strings.Contains(text, word) {
				return "the file holds " + tail(text, 400)
			}
		}
		return ""
	}
}

// parts checks what is written inside an Office file.
func parts(id, prefix string, words ...string) check {
	return func(s *scene, _ called) string {
		text := partsOf(s.contentIn(s.space, s.fill(id)), prefix)
		for _, word := range words {
			if !strings.Contains(text, word) {
				return prefix + " in the file holds " + tail(text, 400)
			}
		}
		return ""
	}
}

// keeps remembers a value of an answer for later uses.
func keeps(name string, path ...string) check {
	return func(s *scene, got called) string {
		value := any(got.Data)
		for _, step := range path {
			switch at := value.(type) {
			case args:
				value = at[step]
			case []any:
				if len(at) == 0 {
					return "the list " + step + " is empty"
				}
				value = at[0]
				if in, ok := value.(args); ok && step != "0" {
					value = in[step]
				}
			default:
				return "there is no " + step
			}
		}
		if s.ids[name], _ = value.(string); s.ids[name] == "" {
			return "there is no " + strings.Join(path, ".")
		}
		return ""
	}
}

// local reads a database of the background program.
func (s *scene) local(query string) string {
	s.Helper()
	path := filepath.Join(filepath.Dir(s.socket), "misty.db")
	out, err := exec.Command("sqlite3", "-readonly", "-cmd", ".timeout 2000", path, s.fill(query)).CombinedOutput()
	if err != nil {
		return err.Error() + ": " + string(out)
	}
	return strings.TrimSpace(string(out))
}

func onMac(want, query string) check {
	return func(s *scene, _ called) string {
		if got := s.local(query); got != s.fill(want) {
			return "the computer's database has " + got + ", not " + s.fill(want)
		}
		return ""
	}
}

// soon waits for a check, for what happens after a tool has answered.
func soon(look check) check {
	return func(s *scene, got called) string {
		wrong := "never looked"
		for end := time.Now().Add(stepLimit / 2); wrong != "" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			wrong = look(s, got)
		}
		return wrong
	}
}
