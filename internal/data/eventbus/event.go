package eventbus

import "errors"

// ErrBrokerEventConflict identifies contradictory immutable event metadata.
var ErrBrokerEventConflict = errors.New("broker event identity conflict")

// ErrBrokerEventOutsideHistory means the event is absent from the authoritative database history.
var ErrBrokerEventOutsideHistory = errors.New("broker event outside database history")
