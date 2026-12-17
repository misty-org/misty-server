package api

import (
	"encoding/json"
	"fmt"
	"strings"
)

func normalizeProviderToken(spec OAuthProviderSpec, raw []byte) (*NormalizedOAuthToken, error) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("invalid_upstream_json")
	}
	src := top
	switch spec.TokenEnvelope {
	case "slack_authed_user":
		if okFlag, exists := top["ok"].(bool); exists && !okFlag {
			return nil, fmt.Errorf("upstream_rejected")
		}
		if au, ok := top["authed_user"].(map[string]any); ok && stringVal(au["access_token"]) != "" {
			src = au
		}
	case "lark_data":
		if data, ok := top["data"].(map[string]any); ok {
			src = data
		}
	}
	accessToken := stringVal(src["access_token"])
	if accessToken == "" {
		return nil, fmt.Errorf("missing_access_token")
	}
	tokenType := stringVal(src["token_type"])
	if tokenType == "" {
		tokenType = "Bearer"
	}
	var expiresIn int64
	if f, ok := src["expires_in"].(float64); ok && f > 0 {
		expiresIn = int64(f)
	}
	return &NormalizedOAuthToken{
		AccessToken:  accessToken,
		RefreshToken: stringVal(src["refresh_token"]),
		TokenType:    tokenType,
		ExpiresIn:    expiresIn,
		Scope:        stringVal(src["scope"]),
	}, nil
}

func stringVal(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}
