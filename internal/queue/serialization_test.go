package queue

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSerializationSQLMatchesReference(t *testing.T) {
	b, err := os.ReadFile("testdata/serialization.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for name, got := range map[string]string{
		"key":                KeySerializationSQL("async_operations", "o"),
		"bank":               BankSerializationSQL("async_operations", "o", ""),
		"bank_consolidation": BankSerializationSQL(`"t".async_operations`, "o", "consolidation"),
	} {
		if norm(got) != want[name] {
			t.Errorf("%s:\n got %s\nwant %s", name, norm(got), want[name])
		}
	}
}

func TestBankSerializationSQLRejectsOtherTypes(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("no panic for retain")
		}
	}()
	BankSerializationSQL("async_operations", "o", "retain")
}
