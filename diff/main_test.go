package diff_test

import (
	"testing"

	"github.com/mykhaliuk/rexdiff/diff"
	"github.com/mykhaliuk/rexdiff/internal/testgit"
)

func TestMain(m *testing.M) { testgit.Main(m) }

func fileOptions(o diff.Options) diff.FileOptions {
	return diff.FileOptions{Width: o.Width, ScrollX: o.ScrollX, Wrap: o.Wrap, Cache: o.Cache}
}
