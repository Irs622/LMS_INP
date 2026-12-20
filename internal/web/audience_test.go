package web

import "testing"

func TestPrincipalAudienceAccess(t *testing.T) {
	cases := []struct {
		name       string
		principal  *Principal
		audience   string
		wantAccess bool
		wantViewer string
	}{
		{"anonymous public", nil, AudienceAll, true, ""},
		{"anonymous internal", nil, AudienceInternalOnly, false, ""},
		{"external learner public", &Principal{Category: "external", Roles: []string{RoleLearner}}, AudienceAll, true, ""},
		{"external learner internal", &Principal{Category: "external", Roles: []string{RoleLearner}}, AudienceInternalOnly, false, ""},
		{"internal learner internal", &Principal{Category: "internal", Roles: []string{RoleLearner}}, AudienceInternalOnly, true, "internal"},
		{"external admin internal", &Principal{Category: "external", Roles: []string{RoleLearningAdmin}}, AudienceInternalOnly, true, "internal"},
		{"external super admin internal", &Principal{Category: "external", Roles: []string{RoleSuperAdmin}}, AudienceInternalOnly, true, "internal"},
		{"external instructor internal", &Principal{Category: "external", Roles: []string{RoleInstructor}}, AudienceInternalOnly, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.principal.CanAccessAudience(tc.audience); got != tc.wantAccess {
				t.Fatalf("CanAccessAudience(%q) = %v, want %v", tc.audience, got, tc.wantAccess)
			}
			if got := tc.principal.ViewerCategory(); got != tc.wantViewer {
				t.Fatalf("ViewerCategory() = %q, want %q", got, tc.wantViewer)
			}
		})
	}
}
