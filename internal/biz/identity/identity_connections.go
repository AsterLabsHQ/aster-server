package identity

import (
	"context"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

const (
	JoinInviteOnly = "invite_only"
	JoinSSO        = "sso"
)

var domainLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// TXTResolver queries DNS TXT records for domain ownership checks.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// TenantDomain is a claimed or verified DNS domain belonging to an organization.
type TenantDomain struct {
	Domain        string     `json:"domain"`
	RecordName    string     `json:"recordName"`
	RecordValue   string     `json:"recordValue"`
	VerifiedAt    *time.Time `json:"verifiedAt"`
	LastCheckedAt *time.Time `json:"lastCheckedAt"`
}

// NormalizeDomain lowercases an ASCII domain name and rejects IPs, single
// labels, and numeric top-level labels without external suffix databases.
func NormalizeDomain(raw string) (string, bool) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	if len(domain) < 3 || len(domain) > 253 {
		return "", false
	}
	for i := range len(domain) {
		if domain[i] > 0x7f {
			return "", false
		}
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return "", false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, label := range labels {
		if !domainLabelPattern.MatchString(label) {
			return "", false
		}
	}
	tld := labels[len(labels)-1]
	hasLetter := false
	for i := range len(tld) {
		if tld[i] >= 'a' && tld[i] <= 'z' {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return "", false
	}
	return domain, true
}

// IdentityConnection is the sign-in service of an organization. Its secret can
// be written, but never read.
type IdentityConnection struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Issuer    string `json:"issuer"`
	ClientID  string `json:"clientId"`
	HasSecret bool   `json:"hasSecret"`
	Status    string `json:"status"`
	Tested    bool   `json:"tested"`
	// LastFailure tells owners why the latest sign-in did not work.
	LastFailure string    `json:"lastFailure,omitempty"`
	Revision    int64     `json:"revision"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// IdentityConnectionInput replaces the configuration. A missing secret keeps
// the present one.
type IdentityConnectionInput struct {
	Name             string  `json:"name"`
	Issuer           string  `json:"issuer"`
	ClientID         string  `json:"clientId"`
	ClientSecret     *string `json:"clientSecret"`
	ExpectedRevision int64   `json:"expectedRevision"`
}

// SignInPolicy governs how members authenticate and how long tokens remain valid.
type SignInPolicy struct {
	PasswordEnabled    bool     `json:"passwordEnabled"`
	JoinMode           string   `json:"joinMode"`
	SessionHours       int      `json:"sessionHours"`
	SSORequired        bool     `json:"ssoRequired"`
	EmergencyMemberIDs []string `json:"emergencyMemberIds"`
	TokenMaxDays       *int     `json:"tokenMaxDays"`
	Revision           int64    `json:"revision"`
}

type SignInPolicyInput struct {
	PasswordEnabled    bool     `json:"passwordEnabled"`
	JoinMode           string   `json:"joinMode"`
	SessionHours       int      `json:"sessionHours"`
	SSORequired        bool     `json:"ssoRequired"`
	EmergencyMemberIDs []string `json:"emergencyMemberIds"`
	TokenMaxDays       *int     `json:"tokenMaxDays"`
	ExpectedRevision   int64    `json:"expectedRevision"`
}

type SignInConnection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type SignInMethods struct {
	Password    bool               `json:"password"`
	TenantName  string             `json:"tenantName"`
	Connections []SignInConnection `json:"connections"`
}

// IdentityLink is a connection that the member can sign in with.
type IdentityLink struct {
	ConnectionID   string    `json:"connectionId"`
	ConnectionName string    `json:"connectionName"`
	LinkedAt       time.Time `json:"linkedAt"`
}

// ConnectionStart sends a browser to a sign-in service.
type ConnectionStart struct {
	URL          string
	BrowserToken string
	ExpiresAt    time.Time
}

// ConnectionReturn is what the sign-in service sent back through the browser.
type ConnectionReturn struct {
	State        string
	Code         string
	Error        string
	BrowserToken string
}

// ConnectionOutcome has a session only for a sign-in.
type ConnectionOutcome struct {
	Purpose string
	Session *MemberSessionCredential
}
