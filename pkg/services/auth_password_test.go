package services

import "testing"

func TestValidateBootstrapCredentials(t *testing.T) {
	tests := []struct {
		name     string
		userName string
		password string
		wantErr  bool
	}{
		{name: "valid", userName: "admin", password: "password123"},
		{name: "valid with separators", userName: "admin_1-2.3", password: "12345678"},
		{name: "valid email-like", userName: "thangmobicl@gmail.com", password: "12345678"},
		{name: "username too short", userName: "ad", password: "password123", wantErr: true},
		{name: "username invalid chars", userName: "admin user", password: "password123", wantErr: true},
		{name: "username too long", userName: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", password: "password123", wantErr: true},
		{name: "password too short", userName: "admin", password: "short", wantErr: true},
		{name: "password too long", userName: "admin", password: "a12345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678", wantErr: true},
		{name: "empty", userName: "", password: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBootstrapCredentials(tt.userName, tt.password)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateBootstrapCredentials(%q, %q) err = %v, wantErr %v", tt.userName, tt.password, err, tt.wantErr)
			}
		})
	}
}

func TestPasswordHashRoundTrip(t *testing.T) {
	hash, err := hashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if !verifyPassword(hash, "correct horse battery staple") {
		t.Fatalf("expected verifyPassword to accept the original password")
	}
	if verifyPassword(hash, "wrong password") {
		t.Fatalf("expected verifyPassword to reject a wrong password")
	}
	if verifyPassword("", "anything") {
		t.Fatalf("expected empty hash to be rejected")
	}
}
