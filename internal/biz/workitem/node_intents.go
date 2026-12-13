package workitem

// NodeIntentStep holds the transaction-bound commands for one item. Apply
// obtains a fresh admission after the preflight of the entire group.
type NodeIntentStep struct {
	Preview func(map[string]string) error
	Apply   func() error
}

// ExecuteNodeBatch verifies every step and its attachment claims before the first write.
func ExecuteNodeBatch(steps []NodeIntentStep) error {
	attachments := make(map[string]string)
	for _, step := range steps {
		if err := step.Preview(attachments); err != nil {
			return err
		}
	}
	for _, step := range steps {
		if err := step.Apply(); err != nil {
			return err
		}
	}
	return nil
}
