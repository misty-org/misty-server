package api

import "strings"

func textExcerpt(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	const maximum = 240
	if len([]rune(value)) <= maximum {
		return value
	}
	return string([]rune(value)[:maximum]) + "…"
}
