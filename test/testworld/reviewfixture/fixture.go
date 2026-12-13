// Package reviewfixture connects integration tests to the extracted review domain.
package reviewfixture

import (
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/review"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
)

type (
	Service                      = reviewbiz.Usecase
	Actor                        = reviewbiz.Actor
	RecordNodeRevision           = review.RecordNodeRevision
	TrimRecordReviewElementInput = reviewbiz.TrimRecordReviewElementInput
	AddRecordReviewElementInput  = reviewbiz.AddRecordReviewElementInput
	RaiseRecordReviewIssueInput  = reviewbiz.RaiseRecordReviewIssueInput
	RaisedRecordReviewIssue      = reviewbiz.RaisedRecordReviewIssue
	RecordReviewIssue            = reviewbiz.RecordReviewIssue
	RecordReviewIssuePage        = reviewbiz.RecordReviewIssuePage
	RecordReviewIssueQuery       = reviewbiz.RecordReviewIssueQuery
	Writer                       = reviewtx.Writer
	Collaborators                = reviewtx.Collaborators
)

func New(conn *sql.DB, collaborators Collaborators) *Service {
	tx := platformdb.NewTxManager(conn)
	return reviewbiz.NewUsecase(review.NewService(tx, collaborators))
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
