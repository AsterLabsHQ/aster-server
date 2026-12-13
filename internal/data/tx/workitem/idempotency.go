package workitem

const (
	IdempotencyReceiptReadSQL   = `SELECT request_hash, response FROM idempotency_keys WHERE `
	IdempotencyReceiptExistsSQL = `SELECT 1 FROM idempotency_keys WHERE `
	IdempotencyReceiptKeySQL    = `tenant_id=$1 AND project_id=$2 AND operation=$3 AND key=$4`
	MemberProjectReceiptSQL     = IdempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id IS NULL`
	MemberRecordReceiptSQL      = IdempotencyReceiptKeySQL + ` AND member_id=$5 AND record_id=$6::uuid`
	InstallationReceiptSQL      = IdempotencyReceiptKeySQL + ` AND installation_id=$5 AND record_id IS NULL`
)
