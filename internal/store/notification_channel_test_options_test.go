package store

import "context"

func WithTestNotificationChannelEndpointValidator(validate func(context.Context, string) error) StoreOption {
	return func(store *Store) { store.channels.validatePublicEndpoint = validate }
}
