package review

import reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"

type (
	Actor                        = reviewmodel.Actor
	TrimRecordReviewElementInput = reviewmodel.TrimRecordReviewElementInput
	AddRecordReviewElementInput  = reviewmodel.AddRecordReviewElementInput
	RaiseRecordReviewIssueInput  = reviewmodel.RaiseRecordReviewIssueInput
	RaisedRecordReviewIssue      = reviewmodel.RaisedRecordReviewIssue
	RecordReviewIssue            = reviewmodel.RecordReviewIssue
	RecordReviewIssuePage        = reviewmodel.RecordReviewIssuePage
	RecordReviewIssueQuery       = reviewmodel.RecordReviewIssueQuery
)
