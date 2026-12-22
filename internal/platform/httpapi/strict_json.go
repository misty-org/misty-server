package api

import (
	"encoding/json"
	"strings"
)

func mustRawJSON(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }

func textExcerpt(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	const maximum = 240
	if len([]rune(value)) <= maximum {
		return value
	}
	return string([]rune(value)[:maximum]) + "…"
}
