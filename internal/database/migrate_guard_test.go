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

func TestCheckMigrateDownTo(t *testing.T) {
	tests := []struct {
		name            string
		appEnv          string
		override        string
		current, target int64
		wantErr         bool
	}{
		{name: "prod 9 to 7 with token", appEnv: "production", override: ProductionMigrateDownOverride, current: 9, target: 7},
		{name: "prod 9 to 0 refused even with token", appEnv: "production", override: ProductionMigrateDownOverride, current: 9, target: 0, wantErr: true},
		{name: "prod 9 to 7 without token", appEnv: "production", current: 9, target: 7, wantErr: true},
		{name: "same version refused", appEnv: "development", current: 9, target: 9, wantErr: true},
		{name: "upgrade via down-to refused", appEnv: "development", current: 7, target: 9, wantErr: true},
		{name: "negative target refused", appEnv: "development", current: 9, target: -1, wantErr: true},
		{name: "zero current refused", appEnv: "development", current: 0, target: 0, wantErr: true},
		{name: "dev 9 to 0 allowed", appEnv: "development", current: 9, target: 0},
		{name: "test 3 to 2 allowed", appEnv: "test", current: 3, target: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckMigrateDownTo(tc.appEnv, tc.override, tc.current, tc.target)
			if tc.wantErr && err == nil {
				t.Fatalf("CheckMigrateDownTo(%q,%d,%d) = nil, want error", tc.appEnv, tc.current, tc.target)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("CheckMigrateDownTo(%q,%d,%d) = %v, want nil", tc.appEnv, tc.current, tc.target, err)
			}
		})
	}
}
