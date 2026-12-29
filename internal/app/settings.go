package app

import (
	"fmt"
	"net/mail"
	"net/url"
	"strconv"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const (
	inMistyConf = "set it in misty.conf [server]"
	inOAuthEnv  = "set it in <MISTY_ROOT>/.env/server/oauth.env"
	inDatabase  = "set it in <MISTY_ROOT>/.env/server/database.env"
	inAPIEnv    = "set it in <MISTY_ROOT>/.env/server/misty.env"
	inStack     = "the stack sets it (compose.yml and the setup service)"
)

var requiredSettings = []struct{ Name, Where string }{
	{"MISTY_URL", inMistyConf},
	{"MISTY_OPEN_SIGNUP", inStack},
	{"MISTY_EMAIL", inMistyConf},
	{"MISTY_SIGNUP_LIMITS", inStack},
	{"MISTY_SPACE_LEVELS", inStack},
	{"MISTY_MIN_APP_VERSION", inMistyConf},
	{"MISTY_PORT", inAPIEnv},
	{"MISTY_ENVIRONMENT", inStack},
	{"DB_HOST", inStack},
	{"DB_PORT", inStack},
	{"DB_USER", inDatabase},
	{"DB_PASSWORD", inStack},
	{"DB_NAME", inDatabase},
	{"MISTY_PUBLIC_API_URL", inStack},
	{"R2_ENDPOINT", inStack},
	{"R2_BUCKET", inStack},
	{"R2_ACCESS_KEY", inStack},
	{"R2_SECRET_KEY", inStack},
	{"LIVEKIT_URL", inStack},
	{"LIVEKIT_API_KEY", inStack},
	{"LIVEKIT_API_SECRET", inStack},
	{"LIVEKIT_ADMIN_URL", inStack},
	{"SPACE_LINK_ENCRYPTION_KEY", inStack},
	{"MISTY_AUTH_SIGNING_KEY", inStack},
	{"MISTY_OPERATOR_TOKEN", inStack},
	{"MISTY_METRICS_TOKEN", inStack},
}

var forbiddenSettings = []string{
	"AI_GATEWAY_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GEMINI_API_KEY",
	"NVIDIA_API_KEY", "SONIOX_API_KEY", "OLLAMA_API_KEY", "OPENAI_COMPATIBLE_API_KEY",
	"VERCEL_OIDC_TOKEN", "MISTY_AGENT_MODEL", "MISTY_AGENT_RUNTIME_URL",
	"MISTY_AGENT_RUNTIME_CONTROL_SECRET", "MISTY_COMPOSIO_API_KEY",
}

func setting(name string) string {
	return strings.TrimSpace(config.Getenv(name))
}

func ValidateSettings() error {
	for _, required := range requiredSettings {
		if setting(required.Name) == "" {
			return fmt.Errorf("%s is required: %s", required.Name, required.Where)
		}
	}
	for _, name := range forbiddenSettings {
		if setting(name) != "" {
			return fmt.Errorf("%s is set, but a Misty server runs no models and holds no model keys; remove it (agents run on each person's computer)", name)
		}
	}
	switch setting("MISTY_ENVIRONMENT") {
	case "production", "development":
	default:
		return fmt.Errorf("MISTY_ENVIRONMENT must be production or development, not %q", setting("MISTY_ENVIRONMENT"))
	}
	for _, name := range []string{"MISTY_OPEN_SIGNUP", "MISTY_EMAIL"} {
		if value := setting(name); value != "on" && value != "off" {
			return fmt.Errorf("%s must be on or off, not %q: %s", name, value, inMistyConf)
		}
	}
	if port, err := strconv.Atoi(setting("MISTY_PORT")); err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("MISTY_PORT must be a port number such as 8080: %s", inAPIEnv)
	}
	if owner := setting("MISTY_OWNER_EMAIL"); owner != "" {
		if address, err := mail.ParseAddress(owner); err != nil || address.Address != owner {
			return fmt.Errorf("MISTY_OWNER_EMAIL must be a plain email address, such as owner@example.com: %s", inMistyConf)
		}
	}
	googleID, googleSecret := setting("GOOGLE_CLIENT_ID"), setting("GOOGLE_CLIENT_SECRET")
	if (googleID == "") != (googleSecret == "") {
		if googleID == "" {
			return fmt.Errorf("GOOGLE_CLIENT_ID is required when GOOGLE_CLIENT_SECRET is set: %s", inOAuthEnv)
		}
		return fmt.Errorf("GOOGLE_CLIENT_SECRET is required when GOOGLE_CLIENT_ID is set: %s", inOAuthEnv)
	}
	if _, err := email.FromEnv(); err != nil {
		return err
	}
	if _, err := push.ConfigFromEnv(); err != nil {
		return err
	}
	if err := api.ValidateSignupLimits(); err != nil {
		return err
	}
	if _, err := db.SpaceLevelsConfigured(); err != nil {
		return err
	}
	if _, err := minimumAppVersion(); err != nil {
		return err
	}
	publicURL, err := url.Parse(setting("MISTY_PUBLIC_API_URL"))
	if err != nil || publicURL.Host == "" || (publicURL.Scheme != "https" && (productionEnvironment() || publicURL.Scheme != "http")) {
		return fmt.Errorf("MISTY_PUBLIC_API_URL must be an absolute https URL")
	}
	if !strings.HasSuffix(strings.TrimRight(publicURL.Path, "/"), "/v1") {
		return fmt.Errorf("MISTY_PUBLIC_API_URL must end in /v1, such as https://misty.example.com/v1: the server answers only under /v1")
	}
	if _, err := liveKitAdminURLFromEnv(); err != nil {
		return err
	}
	if _, _, err := db.ConnectionPoolSettingsFromEnv(); err != nil {
		return err
	}
	if _, err := api.InternalURLFromEnv(); err != nil {
		return err
	}
	return nil
}

func productionEnvironment() bool {
	return setting("MISTY_ENVIRONMENT") == "production"
}
