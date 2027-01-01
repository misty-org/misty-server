package db

import (
	"strings"

	"github.com/misty-org/misty-server/internal/agentrules"
)

// unknownArea stands for a command of Misty that can't be told, which could have read anything.
const unknownArea = "?"

// shortCommands are the commands of `misty` with a word of their own, by the part of Misty they use. The app keeps the
// same list in tools/command_line.rs.
var shortCommands = map[string]string{
	"open": "browser", "search": "browser", "read": "browser", "look": "browser", "find": "browser", "click": "browser",
	"type": "browser", "scroll": "browser", "screenshot": "browser", "close": "browser", "sign-in": "browser",
	"go": "app", "notify": "app", "task": "teams", "tasks": "teams", "spaces": "spaces", "recall": "memory", "remember": "memory",
}

// plainCommands say nothing of anyone's. What `wait` waited for was read before.
var plainCommands = map[string]bool{
	"wait": true, "help": true, "guide": true, "dev": true, "login": true, "logout": true, "hook": true, "cloud": true, "--help": true,
}

var toolAreas = func() map[string]bool {
	areas := map[string]bool{}
	for _, name := range agentrules.ToolNames() {
		area, _, _ := strings.Cut(name, ".")
		areas[area] = true
	}
	return areas
}()

func areaOf(first string) string {
	if area := shortCommands[first]; area != "" {
		return area
	}
	if end := strings.IndexAny(first, "._"); end >= 0 {
		first = first[:end]
	}
	if toolAreas[first] {
		return first
	}
	return unknownArea
}

// areasTyped are the parts of Misty used by what an agent gave the tool `misty`: commands divided by && or a new line.
func areasTyped(line string) []string {
	areas := []string{}
	for _, command := range strings.Split(strings.ReplaceAll(line, "&&", "\n"), "\n") {
		words := strings.Fields(command)
		if len(words) > 0 && words[0] == "misty" {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if first := strings.Trim(words[0], `"'`); !plainCommands[first] {
			areas = append(areas, areaOf(first))
		}
	}
	return areas
}

// areasInShell are the parts of Misty used by the `misty` commands in a shell line.
func areasInShell(line string) []string {
	const divides = " \t\r\n\"'`;|&()"
	areas, starts := []string{}, true
	for line != "" {
		end := strings.IndexAny(line, divides)
		if end < 0 {
			end = len(line)
		}
		word, rest := line[:end], line[end:]
		if word != "" {
			name := word[strings.LastIndexAny(word, `/\`)+1:]
			if name == "misty" || name == "misty.exe" {
				next := strings.TrimLeft(rest, ` "'`)
				if end := strings.IndexAny(next, divides); end >= 0 {
					next = next[:end]
				}
				area := areaOf(next)
				// Elsewhere in a line it is most likely only the name.
				if area != unknownArea || starts && next != "" && !plainCommands[next] {
					areas = append(areas, area)
				}
			}
			starts = false
		}
		if rest == "" {
			break
		}
		starts = starts || !strings.ContainsRune(" \t\r", rune(rest[0]))
		line = rest[1:]
	}
	return areas
}

// used takes in which parts of Misty a step used.
func (turn *savedTurn) used(areas []string) {
	for _, area := range areas {
		if area == unknownArea {
			turn.Private, turn.Outside = true, true
		}
		turn.reached(area)
	}
}
