package compression

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompressionFilterAppliesReplacementAndDeduplicationInOrder(t *testing.T) {
	input := strings.Join([]string{
		"\x1b[32mkeep first\x1b[0m",
		"tag: keep repeat",
		"tag: keep repeat",
		"drop fixture progress",
		"discard unselected noise",
		"keep second",
		"  keep repeat  ",
		"",
		"keep tail",
	}, "\n")
	filter := FilterRule{
		StripAnsi:        true,
		Replace:          []replaceRule{{pattern: regexp.MustCompile(`^tag: `), replacement: ""}},
		StripPatterns:    []*regexp.Regexp{regexp.MustCompile(`^drop `)},
		KeepPatterns:     []*regexp.Regexp{regexp.MustCompile(`^\s*keep|^\s*$`)},
		CollapsePatterns: []*regexp.Regexp{regexp.MustCompile(`^keep repeat$`)},
		Deduplicate:      true,
	}
	got, changed := ApplyFilter(input, filter)
	assert.True(t, changed)
	assert.Equal(t, "keep first\nkeep repeat\nkeep second\n\nkeep tail", got)
	got, changed = ApplyFilter("", filter)
	assert.Empty(t, got)
	assert.False(t, changed)
}

func TestCompressionFilterKeepsPriorityLinesInOrderWithinBudget(t *testing.T) {
	lines := []string{
		"head fixture", "error first", "omitted first noise", "omitted second noise", "error second",
		"omitted third noise", "error third", "omitted fourth noise", "error fourth", "tail fixture",
	}
	filter := FilterRule{MaxLines: 5, HeadLines: 1, TailLines: 2, PriorityPatterns: []*regexp.Regexp{regexp.MustCompile(`^error `)}}
	got, changed := ApplyFilter(strings.Join(lines, "\n"), filter)
	assert.True(t, changed)
	assert.Equal(t, strings.Join([]string{"head fixture", "error first", "error second", "error fourth", "tail fixture"}, "\n"), got)
	assert.NotContains(t, got, "error third")
	assert.NotContains(t, got, "noise")
}

func TestCompressionFilterTruncatesUnprioritizedMiddleAndCharacters(t *testing.T) {
	for _, tc := range []struct {
		name, input, expected string
		filter                FilterRule
		changed               bool
	}{
		{"unprioritized middle", "keep head\nfirst noise\nsecond noise\nkeep tail",
			"keep head\n[compression: truncated middle]\nkeep tail", FilterRule{MaxLines: 3, HeadLines: 1, TailLines: 1}, true},
		{"priority after omitted lines", "keep head\nfirst noise\npriority fixture\nsecond noise\nthird noise\nkeep tail",
			"keep head\n[compression: truncated middle]\npriority fixture\nkeep tail",
			FilterRule{MaxLines: 5, HeadLines: 1, TailLines: 1, PriorityPatterns: []*regexp.Regexp{regexp.MustCompile(`^priority `)}}, true},
		{"character budget", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ",
			"abcdefghijk\n[compression: truncated by chars]\nRSTUVWXYZ", FilterRule{MaxChars: 20}, true},
		{"short input under default retention", "head\nmiddle\ntail", "head\nmiddle\ntail", FilterRule{MaxLines: 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := ApplyFilter(tc.input, tc.filter)
			assert.Equal(t, tc.expected, got)
			assert.Equal(t, tc.changed, changed)
		})
	}
	assert.Equal(t, CategoryGeneric, GetFilter(CommandCategory("fixture-unknown-category")).Category)
}
