// Package reviewfixture connects integration tests to the extracted review domain.
package reviewfixture

import (
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/usecase/reviewaction"
)

type (
	Service                      = reviewaction.Service
	Actor                        = review.Actor
	RecordNodeRevision           = review.RecordNodeRevision
	TrimRecordReviewElementInput = review.TrimRecordReviewElementInput
	AddRecordReviewElementInput  = review.AddRecordReviewElementInput
	RaiseRecordReviewIssueInput  = review.RaiseRecordReviewIssueInput
	RaisedRecordReviewIssue      = review.RaisedRecordReviewIssue
	RecordReviewIssue            = review.RecordReviewIssue
	RecordReviewIssuePage        = review.RecordReviewIssuePage
	RecordReviewIssueQuery       = review.RecordReviewIssueQuery
	Writer                       = reviewkit.Writer
	Collaborators                = reviewkit.Collaborators
)

func New(conn *sql.DB, collaborators Collaborators) *Service {
	tx := platformdb.NewTxManager(conn)
	return reviewaction.NewService(tx, review.NewService(tx, collaborators))
}

func DomainWriter() Writer {
	return review.Writer()
}

// ActorFromCredentials constructs a review Actor from test credentials.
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
