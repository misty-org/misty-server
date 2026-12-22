package api

import (
	"encoding/json"
	"strings"
)

func mustRawJSON(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func textExcerpt(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	const maximum = 240
	if len([]rune(value)) <= maximum {
		return value
	}
	return string([]rune(value)[:maximum]) + "…"
}
