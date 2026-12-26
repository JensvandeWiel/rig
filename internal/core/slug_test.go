package core_test

import (
	"strings"
	"testing"

	"github.com/JensvandeWiel/rig/internal/core"
)

func TestSlug(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		branch, want string
		taken        []string
	}{
		{branch: "feature/Billing_v2", want: "billing-v2"},
		{branch: "feature/billing", taken: []string{"billing"}, want: "feature-billing"},
		{branch: "release/test", want: "release-test"},
		{branch: "", want: "shop-try"},
	} {
		if got := core.Slug(test.branch, "/w/shop-try", test.taken); got != test.want {
			t.Errorf("%q: %q, want %q", test.branch, got, test.want)
		}
	}
	// Nothing left to choose from: a hash, which the folder is part of.
	for _, branch := range []string{"test", "___", strings.Repeat("long-", 30)} {
		one, two := core.Slug(branch, "/a", nil), core.Slug(branch, "/b", nil)
		if one == two || len(one) > 40 || one == "test" || strings.HasPrefix(one, "-") {
			t.Errorf("%q: %q and %q", branch, one, two)
		}
	}
}
