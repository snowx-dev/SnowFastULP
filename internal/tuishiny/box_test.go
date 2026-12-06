package tuishiny

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func TestBoxContents(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)
	lines := Box(84.2, "/tmp/out/badge-sfu-x.gif", 72)
	if len(lines) == 0 {
		t.Fatal("empty box")
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{Title, "high quality", "84.2", "badge-sfu-x.gif"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "\x1b") {
		t.Error("Ascii profile must not emit raw escapes")
	}
}

func TestHQPhraseIntact(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)
	joined := strings.Join(Box(70, "x.gif", 40), "\n")
	if !strings.Contains(joined, hqPhrase) {
		t.Fatalf("phrase split or missing:\n%s", joined)
	}
}

func TestBoxEmptyPath(t *testing.T) {
	if Box(90, "", 80) != nil {
		t.Fatal("empty path must yield nil")
	}
}
