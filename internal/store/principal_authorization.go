package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"ones.local/backend/internal/authz"
)

// AuthorizationSubject exposes identity coordinates from the authentication
// boundary. Store operations still verify live credentials and resource grants.
func (p Principal) AuthorizationSubject() (authz.Subject, error) {
	if !p.IsApplication() {
		return authz.NewMemberSubject(p.TenantID, p.MemberID)
	}
	if p.MemberID != "" {
		return authz.Subject{}, authz.ErrInvalidSubject
	}
	return authz.NewInstallationSubject(p.TenantID, p.AppID, p.InstallationID)
}

// PrincipalFromInstallationBearer builds a legacy business actor without
// losing the live credential proof produced by OpenPlatform authentication.
func PrincipalFromInstallationBearer(bearer authz.InstallationBearer) (Principal, error) {
	subject := bearer.Subject()
	digest := bearer.TokenDigest()
	if subject.Kind() != authz.Installation || digest == [32]byte{} {
		return Principal{}, authz.ErrInvalidSubject
	}
	return Principal{
		TenantID: subject.TenantID(), AppID: subject.ApplicationID(),
		InstallationID: subject.InstallationID(), appTokenDigest: digest,
	}, nil
}

// InstallationBearer returns the credential proof carried by a legacy actor.
// Ordinary members and application worker actors do not carry this proof.
func (p Principal) InstallationBearer() (authz.InstallationBearer, error) {
	subject, err := p.AuthorizationSubject()
	if err != nil {
		return authz.InstallationBearer{}, err
	}
	return authz.NewInstallationBearer(subject, p.appTokenDigest)
}

func recordAuthorizationSubject(actor Principal) (authz.Subject, error) {
	subject, err := actor.AuthorizationSubject()
	if err == nil {
		return subject, nil
	}
	if actor.IsApplication() {
		return authz.Subject{}, invalidApplicationToken()
	}
	return authz.Subject{}, missing("project_not_found", "项目不存在或无法访问")
}

func recordAuthorizationContext(tx *sql.Tx, actor Principal, projectID, permissionID string) (authz.Context, error) {
	subject, err := recordAuthorizationSubject(actor)
	if err != nil {
		return authz.Context{}, err
	}
	if projectID == "" || strings.TrimSpace(projectID) != projectID {
		return authz.Context{}, missing("project_not_found", "项目不存在或无法访问")
	}
	scope, err := authz.NewProjectContext(tx, subject, actor.TenantID, projectID, permissionID)
	if errors.Is(err, authz.ErrSubjectNotAllowed) {
		return authz.Context{}, applicationOperationForbidden()
	}
	return scope, err
}

func authorizeRecordRead(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (recordAccess, error) {
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	return access, err
}

func authorizeRecordResourceRead(ctx context.Context, tx *sql.Tx, actor Principal, projectID, permissionID string) (recordAccess, int64, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	if scope.Subject().Kind() == authz.Installation {
		revision, err := applicationProjectRevision(ctx, tx, actor, projectID, scope.Permission().InstallationScope, false)
		return access, revision, err
	}
	_, revision, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
	access.admin = role == "admin"
	access.projectEditor = role == "editor"
	return access, revision, err
}
