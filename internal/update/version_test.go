package update

import (
	"runtime/debug"
	"testing"
)

func TestGoInstallVersionOnlyTrustsDownloadedModules(t *testing.T) {
	const sum = "h1:mock"
	for _, test := range []struct {
		name string
		main debug.Module
		want string
	}{
		{"release", debug.Module{Path: modulePath, Version: "v1.2.3", Sum: sum}, "1.2.3"},
		{"commit", debug.Module{Path: modulePath, Version: "v1.2.4-0.20260101000000-abcdefabcdef", Sum: sum}, "1.2.4-0.20260101000000-abcdefabcdef"},
		{"checkout of a tagged commit", debug.Module{Path: modulePath, Version: "v1.2.3"}, ""},
		{"checkout", debug.Module{Path: modulePath, Version: "(devel)"}, ""},
		{"another program", debug.Module{Path: "example.com/other", Version: "v1.2.3", Sum: sum}, ""},
	} {
		if got := goInstallVersion(&debug.BuildInfo{Main: test.main}); got != test.want {
			t.Errorf("%s: goInstallVersion = %q, want %q", test.name, got, test.want)
		}
	}
}
