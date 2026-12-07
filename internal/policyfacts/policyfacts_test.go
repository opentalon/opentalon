package policyfacts

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// index returns the facts as record -> attribute -> value for lookups.
func index(facts []Fact) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, f := range facts {
		if out[f.RecordID] == nil {
			out[f.RecordID] = map[string]any{}
		}
		out[f.RecordID][f.Attribute] = f.Value
	}
	return out
}

func TestBuildCallFacts(t *testing.T) {
	call := Call{
		ID:     "c1",
		Plugin: "timly",
		Action: "pay_invoice",
		Args: map[string]string{
			"amount":    "1250.5",
			"reference": "00123",
			"urgent":    "true",
			"recipient": `{"iban":"DE89370400440532013000","name":"ACME"}`,
			"tags":      `["q4","vendor"]`,
			"note":      "pay before friday",
		},
		Params: []Param{
			{Name: "amount", Type: "number"},
			{Name: "reference", Schema: `{"type":"string","pattern":"^[0-9]+$"}`},
			{Name: "urgent", Type: "boolean"},
			{Name: "recipient", Type: "object"},
		},
		FromLLM: true,
	}
	got := index(Build(call, Context{}, nil))[CallRecord]

	want := map[string]any{
		":record/type":              TypeToolCall,
		Attr("call.id"):             "c1",
		Attr("facts.truncated"):     false,
		Attr("tool.plugin"):         "timly",
		Attr("tool.action"):         "pay_invoice",
		Attr("tool.name"):           "timly.pay_invoice",
		Attr("tool.read_only"):      false,
		Attr("tool.from_llm"):       true,
		Attr("arg.amount"):          1250.5,
		Attr("arg.reference"):       "00123",
		Attr("arg.urgent"):          true,
		Attr("arg.recipient.iban"):  "DE89370400440532013000",
		Attr("arg.recipient.name"):  "ACME",
		Attr("arg.tags"):            []any{"q4", "vendor"},
		Attr("arg.tags.count"):      2,
		Attr("arg.note"):            "pay before friday",
		Attr("session.depth"):       0,
		Attr("session.interactive"): false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("facts mismatch\n got: %#v\nwant: %#v", got, want)
	}
}

func TestBuildArrayOfObjectsBecomesChildRecords(t *testing.T) {
	call := Call{
		ID:     "c2",
		Plugin: "erp",
		Action: "create_order",
		Args:   map[string]string{"lines": `[{"sku":"A","qty":2},{"sku":"B","qty":1}]`},
		Params: []Param{{Name: "lines", Type: "array"}},
	}
	idx := index(Build(call, Context{}, nil))

	if got := idx[CallRecord][Attr("arg.lines.count")]; got != 2 {
		t.Fatalf("arg.lines.count = %v, want 2", got)
	}
	child := idx["3"]
	want := map[string]any{
		":record/type":   TypeItem,
		Attr("parent"):   1,
		Attr("path"):     "arg.lines",
		Attr("index"):    1,
		Attr("item.sku"): "B",
		Attr("item.qty"): float64(1),
	}
	if !reflect.DeepEqual(child, want) {
		t.Fatalf("child record mismatch\n got: %#v\nwant: %#v", child, want)
	}
}

func TestTypedArg(t *testing.T) {
	cases := []struct {
		name, raw, typ string
		want           any
	}{
		{"declared string keeps digits", "42", "string", "42"},
		{"declared integer", "42", "integer", float64(42)},
		{"undeclared number decodes", "42", "", float64(42)},
		{"undeclared text stays", "hello", "", "hello"},
		{"undeclared quoted json stays raw", `"x"`, "", `"x"`},
		{"declared number but not json", "abc", "number", "abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := typedArg(c.raw, c.typ); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("typedArg(%q, %q) = %#v, want %#v", c.raw, c.typ, got, c.want)
			}
		})
	}
}

func TestBuildContextFacts(t *testing.T) {
	cx := Context{
		EntityID:    "u-7",
		Group:       "trial",
		ChannelType: "slack",
		Kind:        "chat",
		SessionID:   "s-1",
		Depth:       1,
		Interactive: true,
		Spend:       []Spend{{Window: "24h", Tokens: ptr(int64(9000)), Price: ptr(1.25)}, {Window: "720h"}},
		Prior: []PriorCall{
			{Plugin: "timly", Action: "pay_invoice"},
			{Plugin: "timly", Action: "pay_invoice", Failed: true},
			{Plugin: "timly", Action: "list_invoices"},
		},
		Now: time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC),
	}
	got := index(Build(Call{ID: "c3", Plugin: "p", Action: "a"}, cx, nil))[CallRecord]

	for attr, want := range map[string]any{
		Attr("actor.entity"):                   "u-7",
		Attr("actor.group"):                    "trial",
		Attr("actor.channel_type"):             "slack",
		Attr("actor.kind"):                     "chat",
		Attr("session.id"):                     "s-1",
		Attr("session.depth"):                  1,
		Attr("session.interactive"):            true,
		Attr("spend.tokens_24h"):               int64(9000),
		Attr("spend.price_24h"):                1.25,
		Attr("turn.calls"):                     3,
		Attr("turn.failed_calls"):              1,
		Attr("turn.count.timly.pay_invoice"):   2,
		Attr("turn.count.timly.list_invoices"): 1,
		Attr("now.hour"):                       15,
		Attr("now.weekday"):                    "monday",
	} {
		if !reflect.DeepEqual(got[attr], want) {
			t.Errorf("%s = %#v, want %#v", attr, got[attr], want)
		}
	}
	for _, attr := range []string{"actor.channel", "spend.tokens_720h", "spend.price_720h"} {
		if _, ok := got[Attr(attr)]; ok {
			t.Errorf("%s: unknown context must not produce a fact", attr)
		}
	}
}

func TestBuildResult(t *testing.T) {
	got := index(Build(Call{ID: "c4"}, Context{}, &Result{Structured: `{"status":"paid","total":99.9,"meta":null}`}))[CallRecord]
	for attr, want := range map[string]any{
		Attr("result.failed"): false,
		Attr("result.status"): "paid",
		Attr("result.total"):  99.9,
	} {
		if !reflect.DeepEqual(got[attr], want) {
			t.Errorf("%s = %#v, want %#v", attr, got[attr], want)
		}
	}
	if _, ok := got[Attr("result.meta")]; ok {
		t.Errorf("a null must not produce a fact")
	}

	got = index(Build(Call{ID: "c5"}, Context{}, &Result{Structured: "not json", Failed: true}))[CallRecord]
	if got[Attr("result.failed")] != true {
		t.Errorf("result.failed = %v, want true", got[Attr("result.failed")])
	}
	for attr := range got {
		if strings.HasPrefix(attr, Attr("result.")) && attr != Attr("result.failed") {
			t.Errorf("invalid structured content produced %s", attr)
		}
	}
}

// Every record id must parse as an integer: tln's store rejects any other.
func TestRecordIDsAreIntegers(t *testing.T) {
	call := Call{ID: "toolu_01ABC", Args: map[string]string{"lines": `[{"a":1},{"a":2}]`, "more": `[{"b":1}]`}}
	seen := map[string]bool{}
	for _, f := range Build(call, Context{}, &Result{Structured: `{"rows":[{"c":1}]}`}) {
		if _, err := strconv.Atoi(f.RecordID); err != nil {
			t.Fatalf("record id %q is not an integer", f.RecordID)
		}
		seen[f.RecordID] = true
	}
	if len(seen) != 5 {
		t.Fatalf("got %d records, want 5 (call + 4 items): %v", len(seen), seen)
	}
}

// A model can pad an argument to push facts out; the cap must cost it only
// its own payload, never the host's facts, and must say it cut something.
func TestBuildCapsOnlyThePayload(t *testing.T) {
	big := "["
	for i := 0; i < 2000; i++ {
		if i > 0 {
			big += ","
		}
		big += `{"n":1}`
	}
	big += "]"
	cx := Context{EntityID: "u1", Group: "trial", Spend: []Spend{{Window: "24h", Tokens: ptr(int64(5))}}}
	facts := Build(Call{ID: "c7", Plugin: "p", Action: "a", Args: map[string]string{"lines": big}}, cx, nil)

	payload := 0
	for _, f := range facts {
		if f.RecordID != CallRecord || strings.HasPrefix(f.Attribute, Attr("arg.")) {
			payload++
		}
	}
	if payload > maxPayloadFacts {
		t.Fatalf("payload facts = %d, want at most %d", payload, maxPayloadFacts)
	}
	got := index(facts)[CallRecord]
	for attr, want := range map[string]any{
		Attr("actor.entity"):     "u1",
		Attr("actor.group"):      "trial",
		Attr("spend.tokens_24h"): int64(5),
		Attr("tool.name"):        "p.a",
		Attr("facts.truncated"):  true,
	} {
		if !reflect.DeepEqual(got[attr], want) {
			t.Errorf("%s = %#v, want %#v", attr, got[attr], want)
		}
	}
	if !Truncated(facts) {
		t.Error("Truncated = false for a cut payload")
	}

	deep := `{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"leaf":1}}}}}}}}}}}`
	for _, f := range Build(Call{ID: "c6", Args: map[string]string{"x": deep}}, Context{}, nil) {
		if strings.HasSuffix(f.Attribute, "leaf") {
			t.Fatalf("nesting beyond maxDepth produced %s", f.Attribute)
		}
	}
}

// A rule's attr "x" is looked up with spaces and hyphens as underscores
// (tln's sanitizeIdent); a fact spelled any other way is unreachable.
func TestBuildNamesMatchRuleLookup(t *testing.T) {
	call := Call{ID: "c8", Plugin: "tln-plugin", Action: "check_call",
		Args: map[string]string{"user-id": "7", "full name": "Ada"}}
	cx := Context{Prior: []PriorCall{{Plugin: "mcp-plugin", Action: "get-item"}}}
	got := index(Build(call, cx, nil))[CallRecord]
	for _, attr := range []string{"arg.user_id", "arg.full_name", "turn.count.mcp_plugin.get_item"} {
		if _, ok := got[":attr/"+attr]; !ok {
			t.Errorf("missing :attr/%s; have %v", attr, mapKeys(got))
		}
	}
	if got[Attr("tool.plugin")] != "tln-plugin" {
		t.Errorf("values keep their spelling, got tool.plugin = %v", got[Attr("tool.plugin")])
	}
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// Padding the payload with a large array or object, under names that sort
// first, must not push a plain argument a rule matches on out of the facts.
func TestBuildKeepsTopLevelArgsUnderTheCap(t *testing.T) {
	lines := "["
	for i := 0; i < 3000; i++ {
		if i > 0 {
			lines += ","
		}
		lines += `{"n":1}`
	}
	lines += "]"
	meta := "{"
	for i := 0; i < 3000; i++ {
		if i > 0 {
			meta += ","
		}
		meta += `"k` + strconv.Itoa(i) + `":1`
	}
	meta += "}"
	call := Call{ID: "c8", Plugin: "bank", Action: "pay",
		Args:   map[string]string{"aaa": lines, "aab": meta, "amount": "5000", "zz": "last"},
		Params: []Param{{Name: "amount", Type: "number"}}}
	facts := Build(call, Context{}, &Result{Structured: `{"a":` + lines + `,"status":"ok"}`})

	got := index(facts)[CallRecord]
	for attr, want := range map[string]any{
		Attr("arg.amount"):    5000.0,
		Attr("arg.zz"):        "last",
		Attr("result.status"): "ok",
	} {
		if !reflect.DeepEqual(got[attr], want) {
			t.Errorf("%s = %#v, want %#v", attr, got[attr], want)
		}
	}
	if !Truncated(facts) {
		t.Error("Truncated = false for a cut payload")
	}
	if Truncated(Build(Call{ID: "c9", Args: map[string]string{"amount": "1"}}, Context{}, nil)) {
		t.Error("Truncated = true for a small payload")
	}
}
