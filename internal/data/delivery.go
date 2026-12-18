package data

import "github.com/AsterLabsHQ/aster-server/internal/conf"

func NewWebhookKey(cfg conf.Config) []byte { return cfg.Webhook.SigningKey.Bytes() }
