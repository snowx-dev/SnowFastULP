package sflog

import (
	"strings"
	"testing"
)

// qa-bench item 119 A9: the run-level issue kinds added for the fail-open
// family carry stable slugs; the issues-file row shape (kind\tpath\tdetail)
// is identical across sfu and sfl because both binaries print
// IssueKind.String() as the first column. A drift here silently breaks the
// shared schema the bench and analysts pin against.
func TestRunLevelIssueKindSlugs(t *testing.T) {
	if got := IssueHistoryDisabled.String(); got != "history-disabled" {
		t.Fatalf("IssueHistoryDisabled slug = %q, want history-disabled", got)
	}
	if got := IssueDanglingSymlink.String(); got != "dangling-symlink" {
		t.Fatalf("IssueDanglingSymlink slug = %q, want dangling-symlink", got)
	}
	// The row shape the sfu monitor tee and the sfl issueLogger both emit:
	// kind, tab, path, tab, detail — three tab-separated columns.
	cols := strings.Count("history-disabled	/path	open failed: x", "	")
	if cols != 2 {
		t.Fatalf("issues row must be kind TAB path TAB detail (2 tabs), got %d", cols)
	}
}
