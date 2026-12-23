package memory

import (
	"fmt"
	"os"
	"testing"

	"kwoi.dev/kwoi/internal/storage"
)

// TestMain runs the store tests with plain and with compressed objects.
func TestMain(m *testing.M) {
	for _, on := range []bool{false, true} {
		if err := storage.SetCompression(on); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if code := m.Run(); code != 0 {
			fmt.Fprintf(os.Stderr, "store tests failed with compression=%v\n", on)
			os.Exit(code)
		}
	}
	os.Exit(0)
}
