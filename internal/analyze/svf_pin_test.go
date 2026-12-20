package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// TestSVFOpsMatchPgfunc pins the numbers of pgfunc's helper -11 to SVFOp, which the rewriter
// passes to it.
func TestSVFOpsMatchPgfunc(t *testing.T) {
	for _, c := range []struct {
		name string
		got  int
		want SVFOp
	}{
		{"CURRENT_DATE", pgfunc.SVFCurrentDate, SVFCurrentDate},
		{"CURRENT_TIME", pgfunc.SVFCurrentTime, SVFCurrentTime},
		{"CURRENT_TIME(n)", pgfunc.SVFCurrentTimeN, SVFCurrentTimeN},
		{"CURRENT_TIMESTAMP", pgfunc.SVFCurrentTimestamp, SVFCurrentTimestamp},
		{"CURRENT_TIMESTAMP(n)", pgfunc.SVFCurrentTimestampN, SVFCurrentTimestampN},
		{"LOCALTIME", pgfunc.SVFLocalTime, SVFLocalTime},
		{"LOCALTIME(n)", pgfunc.SVFLocalTimeN, SVFLocalTimeN},
		{"LOCALTIMESTAMP", pgfunc.SVFLocalTimestamp, SVFLocalTimestamp},
		{"LOCALTIMESTAMP(n)", pgfunc.SVFLocalTimestampN, SVFLocalTimestampN},
		{"CURRENT_ROLE", pgfunc.SVFCurrentRole, SVFCurrentRole},
		{"CURRENT_USER", pgfunc.SVFCurrentUser, SVFCurrentUser},
		{"USER", pgfunc.SVFUser, SVFUser},
		{"SESSION_USER", pgfunc.SVFSessionUser, SVFSessionUser},
		{"CURRENT_CATALOG", pgfunc.SVFCurrentCatalog, SVFCurrentCatalog},
		{"CURRENT_SCHEMA", pgfunc.SVFCurrentSchema, SVFCurrentSchema},
	} {
		if c.got != int(c.want) {
			t.Errorf("%s: pgfunc has %d, analyze.SVFOp is %d", c.name, c.got, c.want)
		}
	}
}
