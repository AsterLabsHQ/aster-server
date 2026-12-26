package identity_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
)

type sentVerificationMail struct {
	target  string
	purpose string
	code    string
}

type sentInvitationMail struct {
	target           string
	organizationName string
	inviterName      string
	link             string
}

type sentEmergencyAccessMail struct {
	target           string
	organizationName string
	actorName        string
	occurredAt       time.Time
}

type captureMailSender struct {
	mu          sync.Mutex
	sent        []sentVerificationMail
	invitations []sentInvitationMail
	emergencies []sentEmergencyAccessMail
	err         error
	beforeSend  func()
}

func (c *captureMailSender) SendVerificationMail(_ context.Context, target, purpose, code string) error {
	if c.beforeSend != nil {
		c.beforeSend()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.sent = append(c.sent, sentVerificationMail{target: target, purpose: purpose, code: code})
	return nil
}

func (c *captureMailSender) SendInvitationMail(_ context.Context, target, organizationName, inviterName, link string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.invitations = append(c.invitations, sentInvitationMail{
		target:           target,
		organizationName: organizationName,
		inviterName:      inviterName,
		link:             link,
	})
	return nil
}

func (c *captureMailSender) SendEmergencyAccessMail(_ context.Context, target, organizationName, actorName string, occurredAt time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.emergencies = append(c.emergencies, sentEmergencyAccessMail{
		target:           target,
		organizationName: organizationName,
		actorName:        actorName,
		occurredAt:       occurredAt,
	})
	return nil
}

func (c *captureMailSender) pop(t *testing.T) sentVerificationMail {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) == 0 {
		t.Fatal("expected a delivered verification mail")
	}
	msg := c.sent[0]
	c.sent = c.sent[1:]
	return msg
}

func (c *captureMailSender) popInvitation(t *testing.T) sentInvitationMail {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.invitations) == 0 {
		t.Fatal("expected a delivered invitation mail")
	}
	msg := c.invitations[0]
	c.invitations = c.invitations[1:]
	return msg
}

func (c *captureMailSender) drainEmergencies() []sentEmergencyAccessMail {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := append([]sentEmergencyAccessMail(nil), c.emergencies...)
	c.emergencies = nil
	return items
}

func (c *captureMailSender) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

func newTestSecrets(t *testing.T) *identity.Secrets {
	t.Helper()
	secrets, err := identity.NewSecrets(bytes.Repeat([]byte{0x31}, 32))
	mustIdentity(t, err)
	return secrets
}

func deliverVerificationCode(t *testing.T, ctx context.Context, svc *identity.Service, sender *captureMailSender) sentVerificationMail {
	t.Helper()
	worked, err := svc.DeliverNextIdentityMail(ctx, sender)
	mustIdentity(t, err)
	if !worked {
		t.Fatal("expected queued verification mail to be delivered")
	}
	return sender.pop(t)
}

func messageCount(t *testing.T, ctx context.Context, db *sql.DB) int {
	t.Helper()
	var n int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM identity_messages`).Scan(&n))
	return n
}

func TestIdentityMailExpiredLeaseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db), identity.WithSecrets(newTestSecrets(t)))
	const email = "expired-lease@example.test"
	user := seedPersonalTestAccount(t, ctx, db, "Lease", "")
	mustIdentity(t, svc.SetAccountContact(ctx, user, "email", email))
	_, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	mustIdentity(t, err)

	sendErr := errors.New("temporary smtp failure")
	for _, test := range []struct {
		name      string
		err       error
		lastRetry bool
	}{
		{"sent", nil, false},
		{"retry", sendErr, false},
		{"retry past deadline", sendErr, true},
	} {
		var token string
		sender := &captureMailSender{err: test.err, beforeSend: func() {
			// Expire the claim without replacing its token during SMTP.
			mustIdentity(t, db.QueryRowContext(ctx, `UPDATE identity_messages
				SET leased_until=clock_timestamp()-interval '1 second',
					expires_at=CASE WHEN $2 THEN statement_timestamp()+interval '1 second' ELSE expires_at END
				WHERE target=$1 AND leased_until>clock_timestamp() RETURNING lease_token::text`,
				email, test.lastRetry).Scan(&token))
		}}
		worked, err := svc.DeliverNextIdentityMail(ctx, sender)
		if !worked || !errors.Is(err, test.err) {
			t.Fatalf("%s: worked=%t err=%v", test.name, worked, err)
		}
		var untouched bool
		mustIdentity(t, db.QueryRowContext(ctx, `SELECT lease_token=$2::uuid AND leased_until<=clock_timestamp()
			AND next_attempt_at=created_at FROM identity_messages WHERE target=$1`, email, token).Scan(&untouched))
		if !untouched {
			t.Fatalf("%s: expired lease settled", test.name)
		}
	}
}

func TestVerificationCodeSignInAndResetOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	tx := platformdb.NewTxManager(db)
	withoutKey := identity.NewService(tx)
	svc := identity.NewService(tx, identity.WithSecrets(newTestSecrets(t)))
	sender := &captureMailSender{}

	const email = "code.owner@example.test"
	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "code-org", Name: "Code org", OwnerEmail: email, OwnerName: "Code owner",
	})
	mustIdentity(t, err)
	otherOrg, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "other-org", Name: "Other org", OwnerEmail: "other.owner@example.test", OwnerName: "Other owner",
	})
	mustIdentity(t, err)

	// Without the identity key, code operations report identity_key_not_configured.
	_, err = withoutKey.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")
	_, _, err = withoutKey.AccountCodeLogin(ctx, created.TenantID, "id", "123456", "browser")
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")
	_, err = withoutKey.ResetAccountPassword(ctx, "id", "123456", "browser", "a valid replacement password")
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")

	// Sign-in by verification code issues account and single-org member sessions with method "code".
	challenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: " " + email + " ",
	})
	mustIdentity(t, err)
	if challenge.ChallengeID == "" || challenge.BrowserToken == "" || !challenge.ExpiresAt.After(challenge.ResendAfter) {
		t.Fatalf("unexpected challenge: %+v", challenge)
	}
	if messageCount(t, ctx, db) != 1 {
		t.Fatalf("queued messages = %d, want 1", messageCount(t, ctx, db))
	}
	mail := deliverVerificationCode(t, ctx, svc, sender)
	if mail.target != email || mail.purpose != identitybiz.VerificationPurposeSignIn {
		t.Fatalf("unexpected delivered mail: %+v", mail)
	}
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("delivered identity_messages row was not deleted")
	}

	account, member, err := svc.AccountCodeLogin(ctx, created.TenantID, challenge.ChallengeID, mail.code, challenge.BrowserToken)
	mustIdentity(t, err)
	if account.Method != "code" || account.Login != email || member == nil || member.TenantID != created.TenantID || member.MemberID != created.MemberID {
		t.Fatalf("unexpected code login sessions: account=%+v member=%+v", account, member)
	}
	// Challenge cannot be reused.
	_, _, err = svc.AccountCodeLogin(ctx, created.TenantID, challenge.ChallengeID, mail.code, challenge.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")

	// Sign-in against an unrelated organization issues only the account session.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds'`)
	second, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	mustIdentity(t, err)
	secondMail := deliverVerificationCode(t, ctx, svc, sender)
	secondAccount, unrelatedMember, err := svc.AccountCodeLogin(ctx, otherOrg.TenantID, second.ChallengeID, secondMail.code, second.BrowserToken)
	mustIdentity(t, err)
	if unrelatedMember != nil || secondAccount.Token == "" {
		t.Fatalf("unexpected unrelated org member session: %+v", unrelatedMember)
	}

	// Reset password revokes prior account and member sessions and works on passwordless accounts.
	resetChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeResetPassword, Kind: "email", Target: email,
	})
	mustIdentity(t, err)
	resetMail := deliverVerificationCode(t, ctx, svc, sender)
	const newPassword = "fresh reset password 123"
	resetAccount, err := svc.ResetAccountPassword(ctx, resetChallenge.ChallengeID, resetMail.code, resetChallenge.BrowserToken, newPassword)
	mustIdentity(t, err)
	if resetAccount.Method != "code" || resetAccount.Login != email {
		t.Fatalf("unexpected reset account session: %+v", resetAccount)
	}
	_, err = svc.ResolveAccountSession(ctx, account.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveAccountSession(ctx, secondAccount.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_account_session")
	_, err = svc.ResolveMemberSession(ctx, created.TenantID, member.Token)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_member_session")
	_, err = svc.ResolveAccountSession(ctx, resetAccount.Token)
	mustIdentity(t, err)

	// Setting the first password for an account with no account_passwords row succeeds.
	noPassUser := seedPersonalTestAccount(t, ctx, db, "No Password", "")
	const noPassEmail = "first.password@example.test"
	mustIdentity(t, svc.SetAccountContact(ctx, noPassUser, "email", noPassEmail))
	firstPassChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeResetPassword, Kind: "email", Target: noPassEmail,
	})
	mustIdentity(t, err)
	firstPassMail := deliverVerificationCode(t, ctx, svc, sender)
	_, err = svc.ResetAccountPassword(ctx, firstPassChallenge.ChallengeID, firstPassMail.code, firstPassChallenge.BrowserToken, "first ever password 123")
	mustIdentity(t, err)
	_, _, err = svc.AccountPasswordLogin(ctx, "", identitybiz.PasswordLoginInput{Login: noPassEmail, Password: "first ever password 123"})
	mustIdentity(t, err)
}

func TestVerificationCodeContactsLifecycleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	tx := platformdb.NewTxManager(db)
	withoutKey := identity.NewService(tx)
	svc := identity.NewService(tx, identity.WithSecrets(newTestSecrets(t)))
	sender := &captureMailSender{}

	const primaryEmail = "primary@example.test"
	const secondaryEmail = "secondary@example.test"
	const takenEmail = "taken@example.test"

	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "contacts-org", Name: "Contacts org", OwnerEmail: primaryEmail, OwnerName: "Owner",
	})
	mustIdentity(t, err)
	_, err = svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "taken-org", Name: "Taken org", OwnerEmail: takenEmail, OwnerName: "Other",
	})
	mustIdentity(t, err)
	account, err := svc.CompleteAccountPasswordSetup(ctx, created.Setup.Token, "contacts test password")
	mustIdentity(t, err)

	_, err = withoutKey.AddAccountContact(ctx, account.Token, "id", "123456", "browser")
	requireIdentityError(t, err, http.StatusConflict, "identity_key_not_configured")

	// Add a second email contact.
	addChallenge, err := svc.RequestVerificationCode(ctx, account.Token, identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeAddContact, Kind: "email", Target: secondaryEmail,
	})
	mustIdentity(t, err)
	addMail := deliverVerificationCode(t, ctx, svc, sender)
	added, err := svc.AddAccountContact(ctx, account.Token, addChallenge.ChallengeID, addMail.code, addChallenge.BrowserToken)
	mustIdentity(t, err)
	if added.Kind != "email" || added.Value != secondaryEmail {
		t.Fatalf("added contact = %+v", added)
	}
	contacts, err := svc.AccountContacts(ctx, account.Token)
	mustIdentity(t, err)
	if len(contacts) != 2 || contacts[0].Value != primaryEmail || contacts[1].Value != secondaryEmail {
		t.Fatalf("contacts = %+v", contacts)
	}

	// Conflict contact_taken is only returned after the verification code is correct.
	takenChallenge, err := svc.RequestVerificationCode(ctx, account.Token, identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeAddContact, Kind: "email", Target: takenEmail,
	})
	mustIdentity(t, err)
	takenMail := deliverVerificationCode(t, ctx, svc, sender)
	wrongCode := "000000"
	if takenMail.code == wrongCode {
		wrongCode = "000001"
	}
	_, err = svc.AddAccountContact(ctx, account.Token, takenChallenge.ChallengeID, wrongCode, takenChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "invalid_verification_code")
	_, err = svc.AddAccountContact(ctx, account.Token, takenChallenge.ChallengeID, takenMail.code, takenChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusConflict, "contact_taken")

	// Deleting one contact leaves the last, which cannot be deleted.
	requireIdentityError(t, svc.DeleteAccountContact(ctx, account.Token, "email", "absent@example.test"), http.StatusNotFound, "account_contact_not_found")
	mustIdentity(t, svc.DeleteAccountContact(ctx, account.Token, "email", secondaryEmail))
	requireIdentityError(t, svc.DeleteAccountContact(ctx, account.Token, "email", primaryEmail), http.StatusConflict, "last_account_contact")

	// Changing contacts requires a sign-in within the last 15 minutes.
	execIdentity(t, ctx, db, `UPDATE account_sessions SET authenticated_at=statement_timestamp()-interval '16 minutes' WHERE user_id=$1`, account.UserID)
	requireIdentityError(t, svc.DeleteAccountContact(ctx, account.Token, "email", primaryEmail), http.StatusForbidden, "recent_authentication_required")
	_, err = svc.AddAccountContact(ctx, account.Token, takenChallenge.ChallengeID, takenMail.code, takenChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "recent_authentication_required")
}

func TestVerificationCodeSecurityBoundariesOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db), identity.WithSecrets(newTestSecrets(t)))
	sender := &captureMailSender{}

	const email = "limits@example.test"
	created, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "limits-org", Name: "Limits org", OwnerEmail: email, OwnerName: "Owner",
	})
	mustIdentity(t, err)
	account, err := svc.CompleteAccountPasswordSetup(ctx, created.Setup.Token, "limits account password")
	mustIdentity(t, err)

	// Five wrong codes lock out the challenge so the sixth right code fails.
	c1, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	mustIdentity(t, err)
	m1 := deliverVerificationCode(t, ctx, svc, sender)
	wrong := "999999"
	if m1.code == wrong {
		wrong = "999998"
	}

	// Another valid browser token and wrong purposes fail without burning the challenge's attempts.
	otherBrowserChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeResetPassword, Kind: "email", Target: email,
	})
	mustIdentity(t, err)
	deliverVerificationCode(t, ctx, svc, sender)
	_, _, err = svc.AccountCodeLogin(ctx, "", c1.ChallengeID, m1.code, otherBrowserChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")
	_, err = svc.ResetAccountPassword(ctx, c1.ChallengeID, m1.code, c1.BrowserToken, "new valid password 123")
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")
	_, err = svc.AddAccountContact(ctx, account.Token, c1.ChallengeID, m1.code, c1.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "invalid_verification_code")

	for range 5 {
		_, _, err = svc.AccountCodeLogin(ctx, "", c1.ChallengeID, wrong, c1.BrowserToken)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")
	}
	var attempts int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT attempts FROM verification_challenges WHERE id=$1`, c1.ChallengeID).Scan(&attempts))
	if attempts != 5 {
		t.Fatalf("attempts = %d, want 5", attempts)
	}
	_, _, err = svc.AccountCodeLogin(ctx, "", c1.ChallengeID, m1.code, c1.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")

	// Resend interval (60s) blocks the same target and purpose, then succeeds after 60s.
	_, err = svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	requireIdentityError(t, err, http.StatusTooManyRequests, "verification_code_rate_limited")

	// Expiry rejects the right code.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE id=$1`, c1.ChallengeID)
	expiring, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	mustIdentity(t, err)
	expiringMail := deliverVerificationCode(t, ctx, svc, sender)
	execIdentity(t, ctx, db, `UPDATE verification_challenges
		SET created_at=statement_timestamp()-interval '11 minutes', expires_at=statement_timestamp()-interval '1 minute'
		WHERE id=$1`, expiring.ChallengeID)
	_, _, err = svc.AccountCodeLogin(ctx, "", expiring.ChallengeID, expiringMail.code, expiring.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")

	// Daily limit (10 codes per target and day): 3 already exist for email; 7 more succeed, 11th fails.
	for i := range 7 {
		execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds'
			WHERE target=$1 AND created_at>statement_timestamp()-interval '60 seconds'`, email)
		_, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
			Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
		})
		if err != nil {
			t.Fatalf("request %d/10 failed: %v", i+4, err)
		}
		deliverVerificationCode(t, ctx, svc, sender)
	}
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds'
		WHERE target=$1 AND created_at>statement_timestamp()-interval '60 seconds'`, email)
	_, err = svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: email,
	})
	requireIdentityError(t, err, http.StatusTooManyRequests, "verification_code_rate_limited")

	// Unknown address stores a challenge with NULL user_id and queues no message.
	unknown, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: "nobody@example.test",
	})
	mustIdentity(t, err)
	if unknown.ChallengeID == "" || unknown.BrowserToken == "" {
		t.Fatalf("unknown address did not return normal challenge: %+v", unknown)
	}
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("unknown address queued an email message")
	}
	if worked, err := svc.DeliverNextIdentityMail(ctx, sender); err != nil || worked || sender.count() != 0 {
		t.Fatalf("unexpected delivery for unknown address: worked=%t err=%v count=%d", worked, err, sender.count())
	}

	// Managed accounts never get a verification code.
	_, err = svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "managed-only", Name: "Managed only", OwnerLogin: "managed-owner", OwnerName: "Managed owner",
	})
	mustIdentity(t, err)
	_, err = svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: "managed-owner",
	})
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_account_contact")
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("managed account queued an email message")
	}

	// Delivery queue stays idle without a sender, retries failures, deletes expired messages,
	// and cleanup prunes expired challenges past the 24-hour daily window.
	retryEmail := "retry@example.test"
	retryUser := seedPersonalTestAccount(t, ctx, db, "Retry", "")
	mustIdentity(t, svc.SetAccountContact(ctx, retryUser, "email", retryEmail))
	_, err = svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: retryEmail,
	})
	mustIdentity(t, err)
	if worked, err := svc.DeliverNextIdentityMail(ctx, nil); err != nil || worked || messageCount(t, ctx, db) != 1 {
		t.Fatalf("nil sender should stay idle: worked=%t err=%v messages=%d", worked, err, messageCount(t, ctx, db))
	}
	sender.err = errors.New("temporary smtp failure")
	if worked, err := svc.DeliverNextIdentityMail(ctx, sender); !worked || err == nil {
		t.Fatalf("expected delivery failure retry: worked=%t err=%v", worked, err)
	}
	if messageCount(t, ctx, db) != 1 {
		t.Fatal("failed delivery deleted message before expiry")
	}
	execIdentity(t, ctx, db, `UPDATE identity_messages SET next_attempt_at=statement_timestamp()-interval '1 second'`)
	sender.err = nil
	deliverVerificationCode(t, ctx, svc, sender)
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("retried delivery did not delete message")
	}

	// Expired messages are deleted without sending.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, retryEmail)
	_, err = svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeSignIn, Kind: "email", Target: retryEmail,
	})
	mustIdentity(t, err)
	execIdentity(t, ctx, db, `UPDATE identity_messages SET created_at=statement_timestamp()-interval '11 minutes', expires_at=statement_timestamp()-interval '1 minute' WHERE target=$1`, retryEmail)
	if worked, err := svc.DeliverNextIdentityMail(ctx, sender); err != nil || worked || sender.count() != 0 || messageCount(t, ctx, db) != 0 {
		t.Fatalf("expired message not deleted cleanly: worked=%t err=%v sent=%d left=%d", worked, err, sender.count(), messageCount(t, ctx, db))
	}

	// Cleanup deletes challenges expired >24h ago and expired messages, while preserving recent ones.
	execIdentity(t, ctx, db, `UPDATE verification_challenges
		SET created_at=statement_timestamp()-interval '26 hours', expires_at=statement_timestamp()-interval '25 hours'
		WHERE id=$1`, c1.ChallengeID)
	cleaned, err := svc.CleanupExpiredMemberSessions(ctx)
	mustIdentity(t, err)
	if cleaned != 1 {
		t.Fatalf("cleanup removed %d rows, want 1", cleaned)
	}
}

func TestAccountRegistrationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db := openIdentityTestDB(t, ctx)
	svc := identity.NewService(platformdb.NewTxManager(db), identity.WithSecrets(newTestSecrets(t)))
	sender := &captureMailSender{}
	const accountOrigin = "https://account.example.test"

	adminCreated, err := svc.CreatePlatformAdmin(ctx, "reg.admin@example.test", "Reg Admin")
	mustIdentity(t, err)
	adminSession, err := svc.CompleteAccountPasswordSetup(ctx, adminCreated.Setup.Token, "reg admin password 123")
	mustIdentity(t, err)

	org, err := svc.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "reg-org", Name: "Reg Org", OwnerEmail: "reg.owner@example.test", OwnerName: "Reg Owner",
	})
	mustIdentity(t, err)
	owner, err := authz.NewMemberSubject(org.TenantID, org.MemberID)
	mustIdentity(t, err)

	// 0. Single-address defaults close registration for uninvited addresses before any platform_settings row exists.
	singleUninvited, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: "single.default@example.test", SingleAddress: true,
	})
	mustIdentity(t, err)
	if singleUninvited.ChallengeID == "" || messageCount(t, ctx, db) != 0 {
		t.Fatalf("single-address default registration queued mail: id=%q messages=%d",
			singleUninvited.ChallengeID, messageCount(t, ctx, db))
	}

	// 1. Open registration without password creates a self_registration personal account and issues an account session.
	const noPassEmail = "new.nopass@example.test"
	c1, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: " " + noPassEmail + " ",
	})
	mustIdentity(t, err)
	m1 := deliverVerificationCode(t, ctx, svc, sender)
	if m1.purpose != identitybiz.VerificationPurposeRegister || m1.target != noPassEmail {
		t.Fatalf("unexpected register mail: %+v", m1)
	}
	noPassAccount, err := svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: c1.ChallengeID, Code: m1.code, Name: "No Pass User",
	}, c1.BrowserToken)
	mustIdentity(t, err)
	if noPassAccount.Method != "code" || noPassAccount.Login != noPassEmail || noPassAccount.Name != "No Pass User" {
		t.Fatalf("unexpected registered session without password: %+v", noPassAccount)
	}
	var creationSource string
	var hasPasswordRow bool
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT creation_source,
		EXISTS (SELECT 1 FROM account_passwords p WHERE p.user_id=u.id)
		FROM users u WHERE u.id=$1`, noPassAccount.UserID).Scan(&creationSource, &hasPasswordRow))
	if creationSource != "self_registration" || hasPasswordRow {
		t.Fatalf("registered user source=%q hasPasswordRow=%t", creationSource, hasPasswordRow)
	}

	// 2. Open registration with password stores the password and allows password login.
	const withPassEmail, chosenPassword = "new.withpass@example.test", "chosen registration password 123"
	c2, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: withPassEmail,
	})
	mustIdentity(t, err)
	m2 := deliverVerificationCode(t, ctx, svc, sender)
	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: c2.ChallengeID, Code: m2.code, Name: "With Pass User", Password: "short",
	}, c2.BrowserToken)
	requireIdentityError(t, err, http.StatusBadRequest, "invalid_password")
	withPassAccount, err := svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: c2.ChallengeID, Code: m2.code, Name: "With Pass User", Password: chosenPassword,
	}, c2.BrowserToken)
	mustIdentity(t, err)
	if withPassAccount.Login != withPassEmail {
		t.Fatalf("unexpected registered session with password: %+v", withPassAccount)
	}
	_, _, err = svc.AccountPasswordLogin(ctx, "", identitybiz.PasswordLoginInput{Login: withPassEmail, Password: chosenPassword})
	mustIdentity(t, err)

	// 3. Address already taken still receives a code, refuses wrong codes first, and reports contact_taken after proving the address.
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, noPassEmail)
	takenChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: noPassEmail,
	})
	mustIdentity(t, err)
	takenMail := deliverVerificationCode(t, ctx, svc, sender)
	wrong := "000000"
	if takenMail.code == wrong {
		wrong = "000001"
	}
	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: takenChallenge.ChallengeID, Code: wrong, Name: "Taken Probe",
	}, takenChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")
	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: takenChallenge.ChallengeID, Code: takenMail.code, Name: "Taken Probe",
	}, takenChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusConflict, "contact_taken")

	// 4. Five wrong codes lock out a registration challenge so the sixth right code fails.
	c5, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: "five.wrong@example.test",
	})
	mustIdentity(t, err)
	m5 := deliverVerificationCode(t, ctx, svc, sender)
	badCode := "111111"
	if m5.code == badCode {
		badCode = "111112"
	}
	for range 5 {
		_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
			ChallengeID: c5.ChallengeID, Code: badCode, Name: "Five Wrong",
		}, c5.BrowserToken)
		requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")
	}
	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: c5.ChallengeID, Code: m5.code, Name: "Five Wrong",
	}, c5.BrowserToken)
	requireIdentityError(t, err, http.StatusUnauthorized, "invalid_verification_code")

	// 5. Two parallel registrations for the same address create exactly one account.
	const raceEmail = "parallel.reg@example.test"
	raceChallenge1, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: raceEmail,
	})
	mustIdentity(t, err)
	raceMail1 := deliverVerificationCode(t, ctx, svc, sender)
	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, raceEmail)
	raceChallenge2, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: raceEmail,
	})
	mustIdentity(t, err)
	raceMail2 := deliverVerificationCode(t, ctx, svc, sender)

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, attempt := range []struct {
		challenge identitybiz.VerificationChallenge
		code      string
	}{
		{raceChallenge1, raceMail1.code},
		{raceChallenge2, raceMail2.code},
	} {
		go func() {
			<-start
			_, err := svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
				ChallengeID: attempt.challenge.ChallengeID, Code: attempt.code, Name: "Parallel User",
			}, attempt.challenge.BrowserToken)
			results <- err
		}()
	}
	close(start)
	var okCount, conflictCount int
	for range 2 {
		err := <-results
		if err == nil {
			okCount++
		} else if errs.HasCode(err, "contact_taken") {
			conflictCount++
		} else {
			t.Fatalf("unexpected parallel registration error: %v", err)
		}
	}
	var raceContacts int
	mustIdentity(t, db.QueryRowContext(ctx, `SELECT count(*) FROM account_contacts WHERE kind='email' AND normalized_value=$1`, raceEmail).Scan(&raceContacts))
	if okCount != 1 || conflictCount != 1 || raceContacts != 1 {
		t.Fatalf("parallel registration ok=%d conflict=%d contacts=%d, want 1, 1, 1", okCount, conflictCount, raceContacts)
	}

	// 6. Registration closed in the meantime rejects RegisterAccount with 403 registration_closed.
	inFlight, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: "closed.midflight@example.test",
	})
	mustIdentity(t, err)
	inFlightMail := deliverVerificationCode(t, ctx, svc, sender)

	_, err = svc.UpdatePlatformSettings(ctx, adminSession.Token, "req-close-reg", identitybiz.PlatformSettings{
		RegistrationOpen:     false,
		OrganizationCreation: identitybiz.OrganizationCreationAnyAccount,
		AllowedMethods:       []string{"password", "code", "sso"},
		Revision:             0,
	})
	mustIdentity(t, err)

	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: inFlight.ChallengeID, Code: inFlightMail.code, Name: "Midflight Closed",
	}, inFlight.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "registration_closed")

	// When closed and uninvited, requesting a code returns the normal response without queueing mail.
	uninvited, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: "uninvited.closed@example.test",
	})
	mustIdentity(t, err)
	if uninvited.ChallengeID == "" || uninvited.BrowserToken == "" {
		t.Fatalf("closed uninvited request did not return normal challenge: %+v", uninvited)
	}
	if messageCount(t, ctx, db) != 0 {
		t.Fatal("closed uninvited registration queued mail")
	}

	// 7. Closed registration with an open, valid invitation sends mail and registers cleanly.
	const invitedEmail, expiredInviteEmail = "invited.closed@example.test", "expired.invite@example.test"
	invitations, err := svc.CreateTenantInvitations(ctx, owner, "req-reg-invites", accountOrigin, identitybiz.CreateTenantInvitationsInput{
		Targets: []string{invitedEmail, expiredInviteEmail},
	})
	mustIdentity(t, err)
	// Drain the invitation emails from the queue before testing registration code delivery.
	for range 2 {
		worked, err := svc.DeliverNextIdentityMail(ctx, sender)
		mustIdentity(t, err)
		if !worked {
			t.Fatal("expected invitation mail delivery")
		}
	}

	invitedChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: invitedEmail,
	})
	mustIdentity(t, err)
	invitedMail := deliverVerificationCode(t, ctx, svc, sender)
	invitedAccount, err := svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: invitedChallenge.ChallengeID, Code: invitedMail.code, Name: "Invited Newcomer",
	}, invitedChallenge.BrowserToken)
	mustIdentity(t, err)
	if invitedAccount.Login != invitedEmail {
		t.Fatalf("unexpected invited registration session: %+v", invitedAccount)
	}

	// 8. Closed registration with an expired invitation queues no mail and rejects an in-flight code.
	expiringChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: expiredInviteEmail,
	})
	mustIdentity(t, err)
	expiringMail := deliverVerificationCode(t, ctx, svc, sender)
	execIdentity(t, ctx, db, `UPDATE tenant_invitations
		SET created_at=statement_timestamp()-interval '8 days', expires_at=statement_timestamp()-interval '1 minute'
		WHERE (tenant_id,id)=($1,$2)`, org.TenantID, invitations[1].ID)
	_, err = svc.RegisterAccount(ctx, false, identitybiz.RegisterAccountInput{
		ChallengeID: expiringChallenge.ChallengeID, Code: expiringMail.code, Name: "Expired Invitee",
	}, expiringChallenge.BrowserToken)
	requireIdentityError(t, err, http.StatusForbidden, "registration_closed")

	execIdentity(t, ctx, db, `UPDATE verification_challenges SET created_at=statement_timestamp()-interval '61 seconds' WHERE target=$1`, expiredInviteEmail)
	expiredChallenge, err := svc.RequestVerificationCode(ctx, "", identitybiz.RequestVerificationCodeInput{
		Purpose: identitybiz.VerificationPurposeRegister, Kind: "email", Target: expiredInviteEmail,
	})
	mustIdentity(t, err)
	if expiredChallenge.ChallengeID == "" || messageCount(t, ctx, db) != 0 {
		t.Fatalf("expired invitation should return challenge without mail: id=%q messages=%d",
			expiredChallenge.ChallengeID, messageCount(t, ctx, db))
	}
}
