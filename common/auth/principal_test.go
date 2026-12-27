package auth

import "testing"

func TestCanDependsOnKind(t *testing.T) {
	everything := append([]Scope{TelemetryWrite, Internal}, Grantable...)
	run := ForRun("r1", "p1", "s1")
	unbound := run
	unbound.Projects = nil

	for name, tc := range map[string]struct {
		who     Principal
		allowed []Scope
		denied  []Scope
	}{
		"user": {
			who:     Principal{Kind: User, ID: "u1"},
			allowed: []Scope{KeysWrite, RunsStart},
			denied:  []Scope{JobsExecute, TelemetryWrite, Internal},
		},
		"service": {
			who:     Principal{Kind: Service, ID: "service"},
			allowed: []Scope{Internal, ScenariosRead},
			denied:  []Scope{KeysWrite, SecretsWrite, RunsStart, JobsExecute, TelemetryWrite},
		},
		"key has only what it was given": {
			who:     Principal{Kind: Key, ID: "k1", Scopes: []Scope{JobsExecute}},
			allowed: []Scope{JobsExecute},
			denied:  []Scope{RunsRead, TelemetryWrite, Internal},
		},
		"key cannot carry a reserved scope": {
			who:    Principal{Kind: Key, ID: "k1", Scopes: everything},
			denied: []Scope{TelemetryWrite, Internal},
		},
		"run":                   {who: run, allowed: []Scope{TelemetryWrite}, denied: Grantable},
		"run without a project": {who: unbound, denied: everything},
		"nobody":                {who: Principal{}, denied: everything},
	} {
		t.Run(name, func(t *testing.T) {
			for _, s := range tc.allowed {
				if !tc.who.Can(s) {
					t.Errorf("%s must be allowed", s)
				}
			}
			for _, s := range tc.denied {
				if tc.who.Can(s) {
					t.Errorf("%s must be denied", s)
				}
			}
		})
	}
}
