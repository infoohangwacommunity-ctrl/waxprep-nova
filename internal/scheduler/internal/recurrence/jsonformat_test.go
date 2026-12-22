package recurrence

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// Stored-format tests. The encoded shape is a contract, not a convenience:
// the persistence layer stores exactly these bytes, so the golden string
// below is pinned character by character in both directions, and the strict
// local-value decoding tables prove every foreign shape is refused instead of
// guessed into a rule set that never meant what it now says.

// goldenStoredJSON is the exact serialized form of goldenRuleSet under the
// current stored version. Field order follows the struct declarations and
// never changes for version 1; a diff here is a new version, not an edit.
const goldenStoredJSON = `{"v":1,"zone":"Europe/Berlin","rules":[` +
	`{"Start":"2026-01-05T07:00:00","Step":{"Count":1,"Unit":"days"},` +
	`"Selectors":{"Months":[1,7],"DaysOfMonth":[5,-1],"Weekdays":[{"Day":1,"Position":0}],` +
	`"Hours":[7,17],"Minutes":[0,30]},"SetPosition":[1,-1],"Until":"2027-12-31","Count":40},` +
	`{"Start":"2026-03-10T09:15:30","Step":{"Count":0,"Unit":""},` +
	`"Selectors":{"Months":null,"DaysOfMonth":null,"Weekdays":null,"Hours":null,"Minutes":null},` +
	`"SetPosition":null,"Until":null,"Count":0}],` +
	`"exclusions":["2026-07-01T09:00:00"],"extras":["2026-08-01T06:30:00"]}`

// goldenRuleSet is the fixed example the golden string pins: one rich daily
// rule carrying every selector kind and both bounds, one one-shot rule, an
// exclusion and an extra. It is a real grammar: it validates.
func goldenRuleSet() RuleSet {
	return RuleSet{
		Zone: "Europe/Berlin",
		Rules: []Rule{
			{
				Start: at(2026, time.January, 5, 7, 0, 0),
				Step:  Step{Count: 1, Unit: UnitDays},
				Selectors: Selectors{
					Months:      []time.Month{time.January, time.July},
					DaysOfMonth: []int{5, -1},
					Weekdays:    []WeekdaySelection{{Day: time.Monday, Position: 0}},
					Hours:       []int{7, 17},
					Minutes:     []int{0, 30},
				},
				SetPosition: []int{1, -1},
				Until:       date(2027, time.December, 31),
				Count:       40,
			},
			{
				Start: at(2026, time.March, 10, 9, 15, 30),
				Step:  Step{},
			},
		},
		Exclusions: []LocalDateTime{at(2026, time.July, 1, 9, 0, 0)},
		Extras:     []LocalDateTime{at(2026, time.August, 1, 6, 30, 0)},
	}
}

// TestStoredGoldenEncoding pins the serialized contract in both directions:
// encoding the fixed rule set must produce exactly the golden bytes, and the
// golden bytes must decode back to exactly that rule set. The golden example
// is also proven to be a grammar a schedule could carry: it validates.
func TestStoredGoldenEncoding(t *testing.T) {
	rs := goldenRuleSet()
	if err := rs.Validate(limitsFor(365 * 24 * time.Hour)); err != nil {
		t.Fatalf("the golden example must be a valid grammar: %v", err)
	}
	stored, err := rs.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if stored.Version != StoredVersion {
		t.Fatalf("encode: version %d, want %d", stored.Version, StoredVersion)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(raw) != goldenStoredJSON {
		t.Fatalf("stored bytes changed:\n got %s\nwant %s", raw, goldenStoredJSON)
	}

	// The reverse direction starts from the literal bytes, never from the
	// struct, so a field renamed by accident shows up as a decode mismatch.
	var read StoredRuleSet
	if err := json.Unmarshal([]byte(goldenStoredJSON), &read); err != nil {
		t.Fatalf("the golden bytes must decode: %v", err)
	}
	decoded, err := DecodeRuleSet(read)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(decoded, rs) {
		t.Fatalf("decode lost or changed content:\n got %#v\nwant %#v", decoded, rs)
	}

	// A re-encode of the decoded set is byte-identical, pinning losslessness
	// of the whole round trip, nil slices included.
	again, err := decoded.Encode()
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	rawAgain, err := json.Marshal(again)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if string(rawAgain) != goldenStoredJSON {
		t.Fatalf("round trip changed the bytes:\n got %s\nwant %s", rawAgain, goldenStoredJSON)
	}
}

// TestStoredRoundTripIsLossless proves the round trip on a rule set with
// nothing set at all: absent rules, exclusions and extras must survive as nil,
// not become empty slices the deep comparison would reject.
func TestStoredRoundTripIsLossless(t *testing.T) {
	empty := RuleSet{}
	stored, err := empty.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var read StoredRuleSet
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	decoded, err := DecodeRuleSet(read)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(decoded, empty) {
		t.Fatalf("round trip of the empty set changed it:\n got %#v\nwant %#v", decoded, empty)
	}

	// A full grammar round trips the same way.
	full := goldenRuleSet()
	fullRaw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fullRead RuleSet
	if err := json.Unmarshal(fullRaw, &fullRead); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(fullRead, full) {
		t.Fatalf("direct rule-set round trip changed it:\n got %#v\nwant %#v", fullRead, full)
	}
}

// TestStoredVersionFault pins the version guard: only the current stored
// version decodes, and anything else is a validation fault carrying the
// package's version code, never a guess.
func TestStoredVersionFault(t *testing.T) {
	for _, version := range []int{0, 2, 99, -1} {
		stored := StoredRuleSet{Version: version, Zone: "UTC"}
		_, err := DecodeRuleSet(stored)
		if err == nil {
			t.Fatalf("stored version %d must be refused", version)
		}
		code, ok := faults.CodeOf(err)
		if !ok || code != "RECURRENCE-VERSION" {
			t.Fatalf("stored version %d: fault code %q, want RECURRENCE-VERSION", version, code)
		}
		category, _, classified := faults.Classify(err)
		if !classified || category != faults.CategoryValidation {
			t.Fatalf("stored version %d: want a validation fault, got %v", version, err)
		}
	}
	current := StoredRuleSet{Version: StoredVersion, Zone: "UTC"}
	if _, err := DecodeRuleSet(current); err != nil {
		t.Fatalf("the current stored version must decode: %v", err)
	}
}

// TestLocalValueStoredShapes pins the exact rendered forms of the local
// values: fixed-width date, clock and date-time shapes, with the zero date
// and date-time rendering as null so an absent end date survives storage.
func TestLocalValueStoredShapes(t *testing.T) {
	cases := []struct {
		name string
		give any
		want string
	}{
		{"date", date(2027, time.December, 31), `"2027-12-31"`},
		{"clock", LocalClock{Hour: 9, Minute: 15, Second: 30}, `"09:15:30"`},
		{"clock zero", LocalClock{}, `"00:00:00"`},
		{"date-time", at(2026, time.March, 10, 9, 15, 30), `"2026-03-10T09:15:30"`},
		{"date-time boundary", at(9999, time.December, 31, 23, 59, 59), `"9999-12-31T23:59:59"`},
		{"date-time earliest", at(1, time.January, 1, 0, 0, 0), `"0001-01-01T00:00:00"`},
		{"zero date renders null", LocalDate{}, `null`},
		{"zero date-time renders null", LocalDateTime{}, `null`},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.give)
		if err != nil {
			t.Errorf("%s: marshal: %v", tc.name, err)
			continue
		}
		if string(raw) != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, raw, tc.want)
		}
	}
}

// TestLocalValueStrictDecoding pins the decoding tables: each accepted shape
// decodes to the exact local value, and every foreign shape — offsets,
// fractions, missing fields, bad padding, out-of-range fields — is refused
// with the package's format fault, never repaired into a guess.
func TestLocalValueStrictDecoding(t *testing.T) {
	badDateTimes := []string{
		`"2026-03-10T09:15:30Z"`,
		`"2026-03-10T09:15:30+01:00"`,
		`"2026-03-10T09:15:30.5"`,
		`"2026-03-10T09:15:30.500"`,
		`"2026-03-10 09:15:30"`,
		`"2026-03-10T09:15"`,
		`"2026-3-10T09:15:30"`,
		`"2026-03-1T09:15:30"`,
		`"26-03-10T09:15:30"`,
		`"2026-13-10T09:15:30"`,
		`"2026-00-10T09:15:30"`,
		`"2026-03-32T09:15:30"`,
		`"2026-03-00T09:15:30"`,
		`"2026-03-10T24:15:30"`,
		`"2026-03-10T09:60:30"`,
		`"2026-03-10T09:15:60"`,
		`"0000-01-01T00:00:00"`,
		`"10000-01-01T00:00:00"`,
		`"2026-03-10T09:15:30 "`,
		`" 2026-03-10T09:15:30"`,
		`""`,
		`2026`,
		`[2026,3,10]`,
	}
	for _, bad := range badDateTimes {
		var ldt LocalDateTime
		if err := json.Unmarshal([]byte(bad), &ldt); err == nil {
			t.Errorf("local date-time %s was accepted, want refusal", bad)
		} else if code, ok := faults.CodeOf(err); !ok || code != "RECURRENCE-FORMAT" {
			t.Errorf("local date-time %s: fault code %q, want RECURRENCE-FORMAT (%v)", bad, code, err)
		} else {
			// A refused value must not leave partial fields behind.
			if ldt != (LocalDateTime{}) {
				t.Errorf("local date-time %s: a refusal left %v behind", bad, ldt)
			}
		}
	}

	badDates := []string{
		`"2026-13-01"`,
		`"2026-01-32"`,
		`"2026-00-01"`,
		`"2026-01-00"`,
		`"26-01-01"`,
		`"2026-1-01"`,
		`"2026-01-01T00:00:00"`,
		`"2026-01-01Z"`,
		`"2026-01-01 "`,
		`""`,
		`7`,
	}
	for _, bad := range badDates {
		var d LocalDate
		if err := json.Unmarshal([]byte(bad), &d); err == nil {
			t.Errorf("local date %s was accepted, want refusal", bad)
		}
	}

	badClocks := []string{
		`"9:15:30"`,
		`"09:15"`,
		`"09:15:30.5"`,
		`"24:00:00"`,
		`"09:60:00"`,
		`"09:15:60"`,
		`"-9:15:30"`,
		`""`,
		`13`,
	}
	for _, bad := range badClocks {
		var c LocalClock
		if err := json.Unmarshal([]byte(bad), &c); err == nil {
			t.Errorf("local clock %s was accepted, want refusal", bad)
		}
	}

	// The accepted shapes decode to the exact values. A nonexistent calendar
	// date such as 2027-02-29 still matches the fixed shape, so the format
	// layer accepts it and validation is what refuses it; that split is what
	// the shape-vs-meaning tables here pin.
	goodDateTimes := []struct {
		raw  string
		want LocalDateTime
	}{
		{`"2026-03-10T09:15:30"`, at(2026, time.March, 10, 9, 15, 30)},
		{`"9999-12-31T23:59:59"`, at(9999, time.December, 31, 23, 59, 59)},
		{`"0001-01-01T00:00:00"`, at(1, time.January, 1, 0, 0, 0)},
	}
	for _, tc := range goodDateTimes {
		var ldt LocalDateTime
		if err := json.Unmarshal([]byte(tc.raw), &ldt); err != nil {
			t.Errorf("local date-time %s must decode: %v", tc.raw, err)
			continue
		}
		if ldt != tc.want {
			t.Errorf("local date-time %s decoded to %v, want %v", tc.raw, ldt, tc.want)
		}
	}
	var nullDateTime LocalDateTime
	if err := json.Unmarshal([]byte(`null`), &nullDateTime); err != nil {
		t.Errorf("null must decode to the zero date-time: %v", err)
	} else if nullDateTime != (LocalDateTime{}) {
		t.Errorf("null decoded to %v, want the zero date-time", nullDateTime)
	}
	var nullDate LocalDate
	if err := json.Unmarshal([]byte(`null`), &nullDate); err != nil {
		t.Errorf("null must decode to the zero date: %v", err)
	} else if nullDate != (LocalDate{}) {
		t.Errorf("null decoded to %v, want the zero date", nullDate)
	}
	var clock LocalClock
	if err := json.Unmarshal([]byte(`"07:08:09"`), &clock); err != nil {
		t.Errorf("local clock must decode: %v", err)
	} else if clock != (LocalClock{Hour: 7, Minute: 8, Second: 9}) {
		t.Errorf("local clock decoded to %v, want 07:08:09", clock)
	}
}
