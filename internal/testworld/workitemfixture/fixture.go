// Package workitemfixture connects integration tests to the extracted workitem domain.
package workitemfixture

import (
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/workitemkit"
)

const (
	MaxRecordCommentBodyBytes  = domainworkitem.MaxRecordCommentBodyBytes
	MaxRecordCommentMentions   = domainworkitem.MaxRecordCommentMentions
	MaxWorkItemAttachmentBytes = domainworkitem.MaxWorkItemAttachmentBytes
)

type (
	Service                                = domainworkitem.Service
	Actor                                  = domainworkitem.Actor
	Option                                 = domainworkitem.Option
	RecordPageQuery                        = domainworkitem.RecordPageQuery
	Member                                 = domainworkitem.Member
	RecordComment                          = domainworkitem.RecordComment
	RecordCommentPage                      = domainworkitem.RecordCommentPage
	CreateRecordCommentInput               = domainworkitem.CreateRecordCommentInput
	UpdateRecordCommentInput               = domainworkitem.UpdateRecordCommentInput
	RecordCommentMentionEventData          = domainworkitem.RecordCommentMentionEventData
	RecordFollower                         = domainworkitem.RecordFollower
	RecordFollowerPage                     = domainworkitem.RecordFollowerPage
	FollowedRecordQuery                    = domainworkitem.FollowedRecordQuery
	FollowedRecord                         = domainworkitem.FollowedRecord
	FollowedRecordPage                     = domainworkitem.FollowedRecordPage
	WorkItemAttachment                     = domainworkitem.WorkItemAttachment
	ProjectRoleDefaultBinding              = domainworkitem.ProjectRoleDefaultBinding
	ProjectRoleDefaultBindings             = domainworkitem.ProjectRoleDefaultBindings
	ReplaceProjectRoleDefaultBindingsInput = domainworkitem.ReplaceProjectRoleDefaultBindingsInput
	ProjectEventResource                   = domainworkitem.ProjectEventResource
	ProjectEventWriter                     = domainworkitem.ProjectEventWriter
	ProjectEventWriterFunc                 = domainworkitem.ProjectEventWriterFunc
	Writer                                 = workitemkit.Writer
)

var (
	WithSearchWriter                = domainworkitem.WithSearchWriter
	WithProjectEvents               = domainworkitem.WithProjectEvents
	ValidRecordCommentID            = domainworkitem.ValidRecordCommentID
	ValidWorkItemID                 = domainworkitem.ValidWorkItemID
	ValidateRecordCommentMentionIDs = domainworkitem.ValidateRecordCommentMentionIDs
	ProjectRoleDefaultKeyLimits     = domainworkitem.ProjectRoleDefaultKeyLimits
	ClearProjectRoleDefaultMemberTx = domainworkitem.ClearProjectRoleDefaultMemberTx
)

// New constructs a workitem Service backed by conn with domain/search comment indexing wired.
func New(conn *sql.DB, opts ...Option) *Service {
	all := make([]Option, 0, len(opts)+1)
	all = append(all, domainworkitem.WithSearchWriter(domainsearch.Writer()))
	all = append(all, opts...)
	return domainworkitem.NewService(platformdb.NewTxManager(conn), all...)
}

// DomainWriter returns the workitem domain's transaction-bound write contracts.
func DomainWriter() Writer {
	return domainworkitem.Writer()
}

// ProjectRoleDefaultCollaborator returns the definition publication collaborator backed by domain/workitem.
func ProjectRoleDefaultCollaborator() configmodel.ProjectRoleDefaultCollaborator {
	return domainworkitem.ProjectRoleDefaultCollaborator()
}

// ActorFromCredentials constructs a workitem Actor from test credentials.
func ActorFromCredentials(tenantID, memberID, appID, installationID, requestID string, bearer authz.InstallationBearer) Actor {
	if appID != "" || installationID != "" {
		if appID == "" {
			appID = "test-application"
		}
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
		if err == nil {
			return Actor{Subject: subject, Bearer: bearer, RequestID: requestID}
		}
		return Actor{Bearer: bearer, RequestID: requestID}
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err == nil {
		return Actor{Subject: subject, RequestID: requestID}
	}
	return Actor{RequestID: requestID}
}
