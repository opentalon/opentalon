package policyfacts

import (
	"reflect"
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
	got := index(Build(call, Context{}))["c1"]

	want := map[string]any{
		":record/type":              TypeToolCall,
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
		Attr("turn.calls"):          0,
		Attr("turn.failed_calls"):   0,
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
	idx := index(Build(call, Context{}))

	if got := idx["c2"][Attr("arg.lines.count")]; got != 2 {
		t.Fatalf("arg.lines.count = %v, want 2", got)
	}
	child := idx["c2#arg.lines[1]"]
	want := map[string]any{
		":record/type":   TypeItem,
		Attr("parent"):   "c2",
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
		Spend:       []Spend{{Window: "24h", Tokens: 9000, Price: 1.25}},
		Prior: []PriorCall{
			{Plugin: "timly", Action: "pay_invoice"},
			{Plugin: "timly", Action: "pay_invoice", Failed: true},
			{Plugin: "timly", Action: "list_invoices"},
		},
		Now: time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC),
	}
	got := index(Build(Call{ID: "c3", Plugin: "p", Action: "a"}, cx))["c3"]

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
	if _, ok := got[Attr("actor.channel")]; ok {
		t.Errorf("empty context fields must not produce facts")
	}
}

func TestBuildResult(t *testing.T) {
	got := index(BuildResult("c4", `{"status":"paid","total":99.9,"meta":null}`, false))["c4"]
	want := map[string]any{
		Attr("result.failed"): false,
		Attr("result.status"): "paid",
		Attr("result.total"):  99.9,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result facts mismatch\n got: %#v\nwant: %#v", got, want)
	}

	if facts := BuildResult("c5", "not json", true); len(facts) != 1 {
		t.Fatalf("invalid structured content: got %d facts, want only result.failed", len(facts))
	}
}

func TestBuildIsBounded(t *testing.T) {
	deep := `{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"leaf":1}}}}}}}}}}}`
	facts := Build(Call{ID: "c6", Args: map[string]string{"x": deep}}, Context{})
	for _, f := range facts {
		if len(f.Attribute) > 0 && f.Attribute[len(f.Attribute)-4:] == "leaf" {
			t.Fatalf("nesting beyond maxDepth produced %s", f.Attribute)
		}
	}

	big := "["
	for i := 0; i < 2000; i++ {
		if i > 0 {
			big += ","
		}
		big += `{"n":1}`
	}
	big += "]"
	if n := len(Build(Call{ID: "c7", Args: map[string]string{"x": big}}, Context{})); n > maxFacts {
		t.Fatalf("got %d facts, want at most %d", n, maxFacts)
	}
}
