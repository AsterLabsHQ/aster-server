package agent

type AskInput struct {
	Question string `json:"question"`
}

type ActionInput struct {
	ExpectedRevision int64  `json:"expectedRevision"`
	QuestionSeq      int64  `json:"questionSeq,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	Answer           string `json:"answer,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type ActivityInput struct {
	Kind    string     `json:"kind"`
	Summary string     `json:"summary,omitempty"`
	Steps   []PlanStep `json:"steps,omitempty"`
}

type ActivitiesInput struct {
	Items []ActivityInput `json:"items"`
}

type UsageInput struct {
	SampleNo     int64  `json:"sampleNo"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CostMicros   *int64 `json:"costMicros,omitempty"`
	Currency     string `json:"currency,omitempty"`
}

type FinishInput struct {
	Status  string      `json:"status"`
	Reason  string      `json:"reason,omitempty"`
	Summary string      `json:"summary,omitempty"`
	Usage   *UsageInput `json:"usage,omitempty"`
}

type StoppedInput struct{}

type ActionResult struct {
	Status      string `json:"status,omitempty"`
	Revision    int64  `json:"revision,omitempty"`
	FirstSeq    int64  `json:"firstSeq,omitempty"`
	LastSeq     int64  `json:"lastSeq,omitempty"`
	QuestionSeq int64  `json:"questionSeq,omitempty"`
	AnswerSeq   int64  `json:"answerSeq,omitempty"`
	ResultSeq   int64  `json:"resultSeq,omitempty"`
	SampleNo    int64  `json:"sampleNo,omitempty"`
	Stop        bool   `json:"stop,omitempty"`
}

type ResumeInfo struct {
	QuestionSeq int64  `json:"questionSeq"`
	AnswerSeq   int64  `json:"answerSeq"`
	Question    string `json:"question,omitempty"`
	Answer      string `json:"answer,omitempty"`
}
