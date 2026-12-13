package webhook

import "time"

// The transport must complete its request within this lease. Stale completions cannot modify a re-leased delivery.
const DeliveryLeaseDuration = 60 * time.Second
