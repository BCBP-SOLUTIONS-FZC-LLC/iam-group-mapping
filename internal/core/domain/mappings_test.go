package domain_test

import (
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

func TestGroupKey_FoldsUnicodeCaseAndNormalizes(t *testing.T) {
	for _, pair := range [][2]string{
		{"Admins", "admins"},
		{"ÄPFEL", "äpfel"},
		{"Straße", "STRASSE"},
		{" équipe ", "Équipe"},
	} {
		if domain.GroupKey(pair[0]) != domain.GroupKey(pair[1]) {
			t.Errorf("GroupKey(%q)=%q != GroupKey(%q)=%q", pair[0], domain.GroupKey(pair[0]), pair[1], domain.GroupKey(pair[1]))
		}
	}
	if domain.GroupKey("admins") == domain.GroupKey("admin") {
		t.Error("distinct names must not share a key")
	}
}
