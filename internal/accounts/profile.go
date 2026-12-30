package accounts

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/wordfilter"
)

var ErrInvalidUsername = errors.New("username must be 3-30 lowercase letters, numbers, or underscores")
var ErrInvalidBuddyName = errors.New("name must be 40 characters or fewer without control characters")
var ErrInvalidPassword = errors.New("password must be at least 8 characters and at most 72 bytes, with a lowercase letter and a special character")

// refusedUsername is an ErrInvalidUsername with its own message.
type refusedUsername struct{}

func (refusedUsername) Error() string { return "that username is not allowed" }

func (refusedUsername) Is(target error) bool { return target == ErrInvalidUsername }

func ValidateNewPassword(password string) error {
	if utf8.RuneCountInString(password) < 8 || len(password) > 72 {
		return ErrInvalidPassword
	}
	lower, special := false, false
	for _, character := range password {
		lower = lower || unicode.IsLower(character)
		special = special || !unicode.IsLetter(character) && !unicode.IsNumber(character)
	}
	if !lower || !special {
		return ErrInvalidPassword
	}
	return nil
}

var ErrUsernameTaken = errors.New("username already taken")

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func NormalizeUsername(username string) (string, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	if len(username) < 3 || len(username) > 30 {
		return "", ErrInvalidUsername
	}
	for _, character := range username {
		if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '_' {
			return "", ErrInvalidUsername
		}
	}
	if !wordfilter.Allows(username) {
		return "", refusedUsername{}
	}
	return username, nil
}

func NormalizeBuddyName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", nil
	}
	if utf8.RuneCountInString(trimmed) > 40 {
		return "", ErrInvalidBuddyName
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", ErrInvalidBuddyName
		}
	}
	return trimmed, nil
}

func DefaultUsernameForEmail(email string) string {
	localPart, _, _ := strings.Cut(NormalizeEmail(email), "@")
	var username strings.Builder
	lastWasUnderscore := false
	for _, character := range localPart {
		allowed := (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '_'
		if allowed {
			username.WriteRune(character)
			lastWasUnderscore = character == '_'
		} else if username.Len() > 0 && !lastWasUnderscore {
			username.WriteByte('_')
			lastWasUnderscore = true
		}
		if username.Len() == 30 {
			break
		}
	}
	result := strings.Trim(username.String(), "_")
	if len(result) < 3 || !wordfilter.Allows(result) {
		return "user_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	}
	return result
}
