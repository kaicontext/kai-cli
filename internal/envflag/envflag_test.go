package envflag

import "testing"

func TestOn(t *testing.T) {
	const name = "ENVFLAG_TEST_SWITCH"
	for value, want := range map[string]bool{
		"1": true, "true": true, " On ": true, "YES": true,
		"": false, "0": false, "off": false, "no": false, "2": false, "enabled": false,
	} {
		t.Setenv(name, value)
		if got := On(name); got != want {
			t.Errorf("On with %s=%q = %v, want %v", name, value, got, want)
		}
	}
}
