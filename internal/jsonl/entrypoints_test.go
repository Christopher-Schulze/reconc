package jsonl

import "context"

// Recover resolves a durable append journal left by an interrupted process.
// Prepared writes and version-2 publications whose commit did not start roll
// back without a callback. Once commit may have started, recovery requires the
// same idempotent callback used by AppendTransaction. A resolved journal only
// needs artifact cleanup and never invokes commit again.
func Recover(path string, commit func() error) error {
	return RecoverContext(context.Background(), path, commit)
}

func Append(path string, record []byte, policy Policy) error {
	return AppendContext(context.Background(), path, record, policy)
}

// RecoverWithLayout resolves one transaction using the exact layout supplied
// to AppendTransactionWithLayout.
func RecoverWithLayout(path string, layout Layout, commit func() error) error {
	return RecoverContextWithLayout(context.Background(), path, layout, commit)
}

// AppendContext writes one record while bounding lock acquisition by the
// caller lifecycle and the default lock timeout.
func AppendContext(ctx context.Context, path string, record []byte, policy Policy) error {
	return AppendContextWithLayout(ctx, path, record, policy, defaultLayout(path))
}

func appendRecordWithLayout(path string, record []byte, layout Layout, maximum int64) (resultErr error) {
	return appendRecordWithLayoutHooks(path, record, layout, maximum, appendOpenHooks{})
}

// AppendTransaction derives and appends one record while holding the same
// cross-process lock used by Append, then runs commit before releasing it.
// It is intended for chained logs whose next record depends on the current
// tail and whose detached head must advance with the append.
func AppendTransaction(path string, policy Policy, prepare func() ([]byte, error), commit func() error) error {
	return AppendTransactionWithLayout(path, policy, defaultLayout(path), prepare, commit)
}

// AppendTransactionWithLayout is AppendTransaction with caller-owned stable
// auxiliary paths and filesystem modes.
func AppendTransactionWithLayout(
	path string,
	policy Policy,
	layout Layout,
	prepare func() ([]byte, error),
	commit func() error,
) error {
	return AppendTransactionContextWithLayout(context.Background(), path, policy, layout, prepare, commit)
}

func Enforce(path string, policy Policy) (EnforceResult, error) {
	return EnforceContext(context.Background(), path, policy)
}

// Inspect reports the cleanup Enforce would perform against the current
// snapshot without creating locks, temp files, or other filesystem state.
func Inspect(path string, policy Policy) (EnforceResult, error) {
	return InspectContext(context.Background(), path, policy)
}
