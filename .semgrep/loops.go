// Test cases for loops.yml. Run with: semgrep --test .semgrep
// The go tool ignores directories starting with ".", so this file is never built.
package loops

import (
	"slices"
	"testing"
)

func searches(names, wanted []string, counts map[string]int) {
	// ok: elohim-slice-search-in-loop
	_ = slices.Contains(names, "aspen")

	for _, name := range wanted {
		// ruleid: elohim-slice-search-in-loop
		if slices.Contains(names, name) {
			return
		}
	}
	for position, name := range wanted {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.Index(names, name) + position
	}
	for name := range counts {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.ContainsFunc(names, func(other string) bool { return other == name })
	}
	for range wanted {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.IndexFunc(names, func(other string) bool { return other == "" })
	}
	for position := 0; position < len(wanted); position++ {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.Contains(names, wanted[position])
	}
	for position := range 3 {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.Contains(names, wanted[position])
	}
	for len(wanted) > 0 {
		// ruleid: elohim-slice-search-in-loop
		_ = slices.Contains(names, wanted[0])
		wanted = wanted[1:]
	}
	for {
		// ruleid: elohim-slice-search-in-loop
		if slices.Contains(names, "") {
			break
		}
	}
	// ruleid: elohim-slice-search-in-loop
	for slices.Contains(names, "") {
		names = names[1:]
	}
	for _, name := range wanted {
		if name != "" {
			visit(func() {
				// ruleid: elohim-slice-search-in-loop
				_ = slices.Contains(names, name)
			})
		}
	}

	// Worked out once, before the first round.
	// ok: elohim-slice-search-in-loop
	for _, name := range names[slices.Index(names, "aspen"):] {
		visit(func() { _ = name })
	}
	// ok: elohim-slice-search-in-loop
	for range names[slices.Index(names, "aspen"):] {
		visit(func() {})
	}

	// A known gap: this searches in each round of the outer loop.
	for _, name := range wanted {
		// todoruleid: elohim-slice-search-in-loop
		for _, other := range names[slices.Index(names, name):] {
			_ = other
		}
	}

	for _, name := range wanted {
		// ok: elohim-slice-search-in-loop
		slices.Sort(names)
		_ = name
	}
}

func subtests(test *testing.T, cases [][]string) {
	for _, names := range cases {
		test.Run("a case", func(test *testing.T) {
			// ok: elohim-slice-search-in-loop
			if !slices.Contains(names, "aspen") {
				test.Error("no aspen")
			}
		})
		// ruleid: elohim-slice-search-in-loop
		_ = slices.Contains(names, "aspen")
	}
}

func visit(action func()) { action() }
