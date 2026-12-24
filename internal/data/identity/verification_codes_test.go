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

type captureMailSender struct {
	mu          sync.Mutex
	sent        []sentVerificationMail
	invitations []sentInvitationMail
	err         error
}

func (c *captureMailSender) SendVerificationMail(_ context.Context, target, purpose, code string) error {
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
