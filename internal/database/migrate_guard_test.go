package database

import "testing"

func TestCheckMigrateDown(t *testing.T) {
	tests := []struct {
		name     string
		appEnv   string
		override string
		wantErr  bool
	}{
		{name: "development without override", appEnv: "development", override: "", wantErr: false},
		{name: "test without override", appEnv: "test", override: "", wantErr: false},
		{name: "empty env without override", appEnv: "", override: "", wantErr: false},
		{name: "production without override", appEnv: "production", override: "", wantErr: true},
		{name: "production with boolean override", appEnv: "production", override: "1", wantErr: true},
		{name: "production with true override", appEnv: "production", override: "true", wantErr: true},
		{name: "production with wrong token", appEnv: "production", override: "I_UNDERSTAND", wantErr: true},
		{name: "production with lowercase token", appEnv: "production", override: "i_understand_schema_rollback", wantErr: true},
		{name: "production with padded token", appEnv: "production", override: " I_UNDERSTAND_SCHEMA_ROLLBACK ", wantErr: true},
		{name: "production with exact token", appEnv: "production", override: ProductionMigrateDownOverride, wantErr: false},
		{name: "Production capitalised without override", appEnv: "Production", override: "", wantErr: true},
		{name: "production padded env without override", appEnv: " production ", override: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckMigrateDown(tc.appEnv, tc.override)
			if tc.wantErr && err == nil {
				t.Fatalf("CheckMigrateDown(%q, %q) = nil, want error", tc.appEnv, tc.override)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("CheckMigrateDown(%q, %q) = %v, want nil", tc.appEnv, tc.override, err)
			}
		})
	}
}
