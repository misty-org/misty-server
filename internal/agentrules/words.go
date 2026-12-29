package agentrules

import (
	"fmt"
	"slices"
	"strings"
)

var choiceWords = map[Choice]string{Yes: "Yes", Ask: "Ask first", No: "No"}

// Words is the document in plain words, for an agent to read before its first use of the page. The Space's rules are
// left out for a page that is only the owner's. nameOf answers "" for a place that isn't open to everyone.
func (p Page) Words(spaceName string, space *Rules, own Rules, nameOf func(key string) string) []string {
	lines := []string{PageIn(p.ID, spaceName)}
	if space != nil {
		lines = append(lines, p.rulesInWords(*space, nameOf)...)
		lines = append(lines, "", "Your owner's own rules for "+p.Title+" in every Space. The stricter one counts.")
	}
	return append(lines, p.rulesInWords(own, nameOf)...)
}

func (p Page) rulesInWords(rules Rules, nameOf func(key string) string) []string {
	lines := []string{"Read: " + choiceWords[rules.Read]}
	for _, group := range p.Groups {
		lines = append(lines, group.Title+": "+choiceWords[rules.group(group.ID)])
	}
	share := "Share outside this Space: "
	if !p.Space {
		share = "Share with other people: "
	}
	lines = append(lines, share+choiceWords[rules.ShareOutside])
	if rules.ChangesPerHour > 0 {
		lines = append(lines, fmt.Sprintf("Limit: %d changes an hour", rules.ChangesPerHour))
	}
	if stricter := stricterPlaces(rules, nameOf); len(stricter) > 0 {
		lines = append(lines, "Stricter places: "+strings.Join(stricter, "; "))
	}
	if notes := strings.TrimSpace(rules.Notes); notes != "" {
		lines = append(lines, "Notes: "+notes)
	}
	return lines
}

func stricterPlaces(rules Rules, nameOf func(key string) string) []string {
	said := []string{}
	unnamed := 0
	for key, place := range rules.Places {
		parts := []string{}
		for _, part := range []struct {
			name   string
			choice Choice
		}{{"read", place.Read}, {"change", place.Change}, {"share outside", place.ShareOutside}} {
			if part.choice == Ask || part.choice == No {
				parts = append(parts, part.name+" "+strings.ToLower(choiceWords[part.choice]))
			}
		}
		if len(parts) == 0 {
			continue
		}
		name := nameOf(key)
		if name == "" {
			unnamed++
			continue
		}
		said = append(said, name+" ("+strings.Join(parts, ", ")+")")
	}
	slices.Sort(said)
	if unnamed > 0 {
		said = append(said, "some private places")
	}
	return said
}
