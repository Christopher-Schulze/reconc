# reconc 0.12.13

Automatic retention preserves successful staged command evidence even when
protected session state already exceeds its storage budget.

- Both command-proof and total-state cleanup protect validated receipts for
  the exact current HEAD and index. A changed candidate still requires fresh
  evidence, and expired or invalid receipts cannot satisfy a gate.
- Cleanup rechecks receipts before deletion. Unreadable candidate state fails
  closed, preserving evidence and reporting the inspection error.
- Protected budget pressure observes the cleanup interval instead of causing
  a scan on every event. Expired and orphaned data are still removed; recent
  usable state is preserved when deleting it cannot achieve the budget.
- Saved reports and unresolved policy decisions use compact JSON. Session
  briefing accepts the same bounded report size as the session report writer.
- Regression coverage exercises staged execution, staged CI and a real Git
  commit hook above budget, including index invalidation and proof renewal.
- The hook compatibility registry recognizes the previous published release.
