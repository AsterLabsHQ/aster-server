package identity

import (
	"regexp"
	"strings"
)

var (
	managedLoginPattern = regexp.MustCompile(`^[a-z][a-z0-9._+-]{2,253}$`)
	emailLoginPattern   = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)
	phoneLoginPattern   = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)
)

type PasswordLoginInput struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type LoginIdentifier struct {
	Kind, Value string `json:"-"`
}

func NormalizeLogin(raw string) (string, bool) {
	login := strings.ToLower(strings.TrimSpace(raw))
	return login, managedLoginPattern.MatchString(login)
}

func NormalizeContact(kind, raw string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch kind {
	case "email":
		return value, len(value) <= 254 && emailLoginPattern.MatchString(value)
	case "phone":
		return value, phoneLoginPattern.MatchString(value)
	default:
		return "", false
	}
}

func ClassifyLogin(raw string) LoginIdentifier {
	if contact, ok := NormalizeContact("email", raw); ok {
		return LoginIdentifier{"email", contact}
	}
	if contact, ok := NormalizeContact("phone", raw); ok {
		return LoginIdentifier{"phone", contact}
	}
	if login, ok := NormalizeLogin(raw); ok {
		return LoginIdentifier{"managed", login}
	}
	return LoginIdentifier{}
}

// PasswordRateLimitKey namespaces managed logins while sharing personal
// identifier buckets across all organization and account entry points.
func PasswordRateLimitKey(tenantID, raw string) string {
	login := ClassifyLogin(raw)
	if login.Kind == "managed" {
		return "managed:" + tenantID + ":" + login.Value
	}
	if login.Kind == "" {
		return "invalid"
	}
	return login.Kind + ":" + login.Value
}
