//go:build !windows

package bmaexecutor

import (
	"fmt"
	"strings"
	"testing"
)

// A read returns at most ReadLineLimit lines and ReadByteLimit bytes; a view
// that stops before the end of the file says so, with the file's line count
// and the offset to read on, so the model reads a long file in as few calls as
// its size needs instead of guessing where a silent cut was. (Inputs are
// float64, as JSON decodes them.)
func TestReadReportsAPartialView(t *testing.T) {
	r := newFileRig(t, CoreOptions{}, nil)
	var long strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	wantExecuted(t, r.call("write", map[string]any{"file_path": "long.txt", "content": long.String()}))

	got := r.call("read", map[string]any{"file_path": "long.txt"})
	if got.IsError || !strings.HasPrefix(got.Text, "line 1\n") || !strings.Contains(got.Text, "line 2000\n") ||
		strings.Contains(got.Text, "line 2001\n") ||
		!strings.HasSuffix(got.Text, "[Lines 1-2000 of 3000. The file continues: read again with offset=2001.]") {
		t.Fatalf("first page = %q…%q", got.Text[:20], got.Text[len(got.Text)-120:])
	}
	if got := r.call("read", map[string]any{"file_path": "long.txt", "offset": 2001.0}); got.IsError ||
		!strings.HasPrefix(got.Text, "line 2001\n") || !strings.HasSuffix(got.Text, "line 3000\n") {
		t.Fatalf("the rest = %+v", got.Text[len(got.Text)-60:])
	}
	if got := r.call("read", map[string]any{"file_path": "long.txt", "offset": 10.0, "limit": 5.0}); got.IsError ||
		got.Text != "line 10\nline 11\nline 12\nline 13\nline 14\n\n[Lines 10-14 of 3000. The file continues: read again with offset=15.]" {
		t.Fatalf("a window = %q", got.Text)
	}

	// 200 lines of 1000 bytes: the byte limit ends the view on a whole line.
	var wide strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&wide, "%04d %s\n", i, strings.Repeat("x", 994))
	}
	wantExecuted(t, r.call("write", map[string]any{"file_path": "wide.txt", "content": wide.String()}))
	got = r.call("read", map[string]any{"file_path": "wide.txt"})
	n := ReadByteLimit / 1000
	if got.IsError || !strings.Contains(got.Text, fmt.Sprintf("%04d ", n)) || strings.Contains(got.Text, fmt.Sprintf("%04d ", n+1)) ||
		!strings.HasSuffix(got.Text, fmt.Sprintf("[Lines 1-%d of 200. The file continues: read again with offset=%d.]", n, n+1)) {
		t.Fatalf("wide page ends %q", got.Text[len(got.Text)-120:])
	}

	// A 56 KB file (the size the old 48 KB cut silently) is read whole in one call.
	var mid strings.Builder
	for mid.Len() < 56<<10 {
		mid.WriteString("Section paragraph: capacity planning, release and failure drill notes.\n")
	}
	wantExecuted(t, r.call("write", map[string]any{"file_path": "mid.md", "content": mid.String()}))
	if got := r.call("read", map[string]any{"file_path": "mid.md"}); got.IsError || got.Text != mid.String() {
		t.Fatalf("56 KB file: %d bytes back of %d", len(got.Text), mid.Len())
	}
}
