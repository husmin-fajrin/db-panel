package proto_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/husmin-fajrin/db-panel/internal/proto"
)

// TestMySQLStatusOmitsPromoteRequestWhenNil: the promote_request field is
// optional both ways. An agent before it sends no key, which reads as nil
// ("unknown"), and a nil field is not sent; a status without the field (an
// older panel's struct) reads the new JSON without an error.
func TestMySQLStatusOmitsPromoteRequestWhenNil(t *testing.T) {
	var old proto.MySQLStatus
	if err := json.Unmarshal([]byte(`{"version":"8.0.36","read_only":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.PromoteRequest != nil {
		t.Errorf("PromoteRequest from JSON without the key = %v, want nil", *old.PromoteRequest)
	}
	b, err := json.Marshal(proto.MySQLStatus{Version: "8.0.36"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "promote_request") {
		t.Errorf("nil PromoteRequest is sent: %s", b)
	}

	for _, v := range []bool{true, false} {
		b, err := json.Marshal(proto.MySQLStatus{Version: "8.0.36", PromoteRequest: &v})
		if err != nil {
			t.Fatal(err)
		}
		var got proto.MySQLStatus
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got.PromoteRequest == nil || *got.PromoteRequest != v {
			t.Errorf("PromoteRequest %v through %s = %v", v, b, got.PromoteRequest)
		}
		// A panel before the field: its struct has no PromoteRequest.
		var before struct {
			Version  string `json:"version"`
			ReadOnly bool   `json:"read_only"`
		}
		if err := json.Unmarshal(b, &before); err != nil || before.Version != "8.0.36" {
			t.Errorf("struct without the field reading %s: %+v, %v", b, before, err)
		}
	}
}

// TestStatusFieldsAbsentDecodeAsNil: an agent before the promote fields
// answers without them; they decode as not reported.
func TestStatusFieldsAbsentDecodeAsNil(t *testing.T) {
	var st proto.MySQLStatus
	if err := json.Unmarshal([]byte(`{"version":"8.0.46","read_only":false,"promote_request":false}`), &st); err != nil {
		t.Fatal(err)
	}
	if st.PromoteOldSource != "" || st.OpenProved != nil || st.PromoteLockStanding != nil {
		t.Errorf("absent fields decoded as %q, %v, %v; want empty, nil, nil", st.PromoteOldSource, st.OpenProved, st.PromoteLockStanding)
	}
	out, err := json.Marshal(proto.MySQLStatus{})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"promote_old_source", "open_proved", "promote_lock_standing"} {
		if strings.Contains(string(out), k) {
			t.Errorf("zero status carries %s: %s", k, out)
		}
	}
}

// TestMySQLStatusFromOlderAgentIsUntested: an agent that does not report
// version_tested reads as untested, even for a version the list holds.
func TestMySQLStatusFromOlderAgentIsUntested(t *testing.T) {
	var old proto.MySQLStatus
	if err := json.Unmarshal([]byte(`{"version":"8.0.46","series":"8.0"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.VersionTested != nil || old.Tested() {
		t.Errorf("older agent: VersionTested = %v, Tested = %v; want nil, false", old.VersionTested, old.Tested())
	}
	for _, v := range []bool{true, false} {
		b, err := json.Marshal(proto.MySQLStatus{Version: "8.0.46", VersionTested: &v})
		if err != nil {
			t.Fatal(err)
		}
		var got proto.MySQLStatus
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got.VersionTested == nil || got.Tested() != v {
			t.Errorf("%s: Tested = %v, want %v", b, got.Tested(), v)
		}
	}
}

// TestProcessCheckFieldsOptional: an older agent's report parses with the
// process check absent ("not checked"), and an unchecked report carries no
// field.
func TestProcessCheckFieldsOptional(t *testing.T) {
	var s proto.HealthSnapshot
	if err := json.Unmarshal([]byte(`{"mysql_ok":true}`), &s); err != nil || s.ProcessCheck != "" || s.ProcessReason != "" {
		t.Fatalf("old report = %+v, %v", s, err)
	}
	b, err := json.Marshal(s)
	if err != nil || strings.Contains(string(b), "process_") {
		t.Fatalf("unchecked report = %s, %v", b, err)
	}
}
