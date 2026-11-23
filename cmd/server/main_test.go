package main

import "testing"

func TestParsePortRange(t *testing.T) {
	ports, err := parsePortRange("7701-7703")
	if err != nil || len(ports) != 3 || ports[0] != 7701 || ports[2] != 7703 {
		t.Fatalf("got %v, %v", ports, err)
	}
	if ports, err := parsePortRange("7701"); err != nil || len(ports) != 1 {
		t.Fatalf("single port: %v, %v", ports, err)
	}
	for _, bad := range []string{"", "abc", "7703-7701", "0-5", "1-70000"} {
		if _, err := parsePortRange(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}
