// Package policyfacts turns a tool call and the context it runs in into flat
// facts that tln policy rules can match on.
//
// Facts are built by the host from data it already holds — the call, the
// action's declared parameters, the verified profile, the session and the
// spend — never by asking a model. A model's arguments are claims about the
// call, so they land under arg.* and a rule can tell them apart from the
// host's own actor.*, session.*, spend.* and turn.* facts.
//
// Attribute names follow tln's store namespacing (":record/type",
// ":attr/<name>"), so the output can be asserted into a tln session as is and
// matched with `attr "<name>"` in a rule. tln rules match one record at a
// time, so the context facts are written onto the call's own record rather
// than onto separate records a rule would have to join.
//
// tln's store keys records by integer id, so the call's record is
// CallRecord ("1") and child records are numbered after it; the call's own
// id travels as the call.id attribute. A rule's `attr "x"` is looked up with
// spaces and hyphens turned into underscores, so attribute names are written
// that way too: the facts for plugin "tln-plugin" or argument "user-id" are
// turn.count.tln_plugin.<action> and arg.user_id.
//
// The host's own facts (tool.*, actor.*, session.*, spend.*, turn.*, now.*)
// are written first and never dropped. Only the call's payload — arg.* and
// result.* — is capped, its top-level values before anything nested; when
// the cap cut it, facts.truncated is true and Truncated says so, so the host
// can refuse a call it could not check in full.
package policyfacts

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CallRecord is the record id of the call itself.
const CallRecord = "1"

// Record types written under ":record/type".
const (
	TypeToolCall = "tool_call"
	TypeItem     = "tool_call.item"
)

// Limits on how much a call's payload may expand into, so a huge or deeply
// nested argument or result cannot turn a policy check into an unbounded
// amount of work.
const (
	maxDepth        = 8
	maxPayloadFacts = 2048
)

// Fact is one entity-attribute-value triple, shaped like the facts
// tln-plugin's evaluate action accepts.
type Fact struct {
	RecordID  string `json:"record_id"`
	Attribute string `json:"attribute"`
	Value     any    `json:"value"`
}

// Param is one declared parameter of the called action: its name, its JSON
// Schema type name and, when the plugin supplied one, its raw JSON Schema
// fragment.
type Param struct {
	Name   string
	Type   string
	Schema string
}

// Call is the tool call a policy is asked about.
type Call struct {
	ID       string
	Plugin   string
	Action   string
	Args     map[string]string
	Params   []Param
	ReadOnly bool
	FromLLM  bool
}

// Spend is the usage recorded for the actor over one window. A nil Tokens or
// Price could not be read and yields no fact, rather than a zero a rule would
// take for the truth.
type Spend struct {
	Window string // e.g. "24h", used in the attribute name
	Tokens *int64
	Price  *float64
}

// PriorCall is a call already made earlier in the same turn.
type PriorCall struct {
	Plugin string
	Action string
	Failed bool
}

// Context is what the host knows about who makes the call and where.
type Context struct {
	EntityID     string
	Group        string
	ChannelID    string
	ChannelType  string
	Kind         string
	SystemSource string
	Language     string

	SessionID      string
	ConversationID string
	CallerPlugin   string
	Depth          int
	Interactive    bool

	Spend []Spend
	Prior []PriorCall
	Now   time.Time
}

// Result is the outcome of a call, for the check after it returned.
type Result struct {
	Structured string // the result's structured JSON; empty for text-only results
	Failed     bool
}

// Build returns the facts for call made in cx, all on CallRecord except for
// arrays of objects, whose elements become child records. A non-nil result
// adds the call's outcome under result.*; text-only results add only
// result.failed, since free text is not something a rule should match on
// without an extraction step.
func Build(call Call, cx Context, result *Result) []Fact {
	b := &builder{next: 2}
	id := CallRecord
	b.add(id, ":record/type", TypeToolCall)
	b.attrIf(id, "call.id", call.ID)
	b.attr(id, "tool.plugin", call.Plugin)
	b.attr(id, "tool.action", call.Action)
	b.attr(id, "tool.name", call.Plugin+"."+call.Action)
	b.attr(id, "tool.read_only", call.ReadOnly)
	b.attr(id, "tool.from_llm", call.FromLLM)

	b.context(id, cx)
	if result != nil {
		b.attr(id, "result.failed", result.Failed)
	}

	// The payload comes last and is the only part the cap applies to. Its
	// top-level values go first and nested ones after, so a large array or
	// object cannot push a plain value such as arg.amount out under the cap.
	b.payload = true
	top := payloadValues(call, result)
	for _, nested := range []bool{false, true} {
		for _, e := range top {
			if isNested(e.v) == nested {
				b.value(id, e.path, e.v, e.depth)
			}
		}
	}
	b.payload = false
	b.attr(id, "facts.truncated", b.truncated)
	return b.facts
}

// Truncated reports whether the cap cut the payload of facts Build returned.
func Truncated(facts []Fact) bool {
	truncated := Attr("facts.truncated")
	for _, f := range facts {
		if f.RecordID == CallRecord && f.Attribute == truncated {
			return f.Value == true
		}
	}
	return false
}

// payloadEntry is one top-level value of a call's payload: an argument, or
// a key of its structured result.
type payloadEntry struct {
	path  string
	v     any
	depth int
}

func payloadValues(call Call, result *Result) []payloadEntry {
	var top []payloadEntry
	types := paramTypes(call.Params)
	for _, name := range sortedKeys(call.Args) {
		top = append(top, payloadEntry{"arg." + name, typedArg(call.Args[name], types[name]), 0})
	}
	if result == nil || result.Structured == "" {
		return top
	}
	var v any
	if json.Unmarshal([]byte(result.Structured), &v) != nil {
		return top
	}
	if m, ok := v.(map[string]any); ok {
		for _, k := range sortedKeys(m) {
			top = append(top, payloadEntry{"result." + k, m[k], 1})
		}
		return top
	}
	return append(top, payloadEntry{"result", v, 0})
}

// isNested reports whether v expands into more than one fact of its own:
// an object, or an array of objects.
func isNested(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		return true
	case []any:
		return hasObject(x)
	}
	return false
}

type builder struct {
	facts []Fact
	next  int // id of the next child record

	payload      bool // adding arg.* / result.* facts, which count against the cap
	payloadFacts int
	truncated    bool
}

func (b *builder) add(record, attribute string, value any) {
	if b.payload {
		if b.payloadFacts >= maxPayloadFacts {
			b.truncated = true
			return
		}
		b.payloadFacts++
	}
	b.facts = append(b.facts, Fact{RecordID: record, Attribute: attribute, Value: value})
}

func (b *builder) attr(record, name string, value any) { b.add(record, Attr(name), value) }

// Attr returns the store attribute name for a rule-level attribute name,
// spelled the way a rule's `attr "<name>"` looks it up.
func Attr(name string) string { return ":attr/" + ruleName.Replace(name) }

// ruleName mirrors tln's planner (sanitizeIdent): a rule's attribute name is
// looked up with spaces and hyphens replaced by underscores.
var ruleName = strings.NewReplacer(" ", "_", "-", "_")

// value flattens v under path: objects into dot paths, arrays of scalars into
// one list value, arrays of objects into child records linked by parent.
func (b *builder) value(record, path string, v any, depth int) {
	if depth > maxDepth {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			b.value(record, path+"."+k, x[k], depth+1)
		}
	case []any:
		if !hasObject(x) {
			b.attr(record, path, x)
			b.attr(record, path+".count", len(x))
			return
		}
		b.attr(record, path+".count", len(x))
		for i, el := range x {
			child := strconv.Itoa(b.next)
			b.next++
			b.add(child, ":record/type", TypeItem)
			b.attr(child, "parent", parentID(record))
			b.attr(child, "path", path)
			b.attr(child, "index", i)
			b.value(child, "item", el, depth+1)
		}
	case nil:
		// An explicit null says nothing a rule can match on.
	default:
		b.attr(record, path, x)
	}
}

func (b *builder) context(id string, cx Context) {
	b.attrIf(id, "actor.entity", cx.EntityID)
	b.attrIf(id, "actor.group", cx.Group)
	b.attrIf(id, "actor.channel", cx.ChannelID)
	b.attrIf(id, "actor.channel_type", cx.ChannelType)
	b.attrIf(id, "actor.kind", cx.Kind)
	b.attrIf(id, "actor.system_source", cx.SystemSource)
	b.attrIf(id, "actor.language", cx.Language)

	b.attrIf(id, "session.id", cx.SessionID)
	b.attrIf(id, "session.conversation", cx.ConversationID)
	b.attrIf(id, "session.caller_plugin", cx.CallerPlugin)
	b.attr(id, "session.depth", cx.Depth)
	b.attr(id, "session.interactive", cx.Interactive)

	for _, s := range cx.Spend {
		if s.Tokens != nil {
			b.attr(id, "spend.tokens_"+s.Window, *s.Tokens)
		}
		if s.Price != nil {
			b.attr(id, "spend.price_"+s.Window, *s.Price)
		}
	}

	// Prior is nil when the caller does not track the turn's calls: no facts
	// then, rather than a turn.calls of 0 a rule would take for the truth.
	if cx.Prior == nil {
		b.now(id, cx.Now)
		return
	}
	failed := 0
	counts := map[string]int{}
	for _, p := range cx.Prior {
		counts[p.Plugin+"."+p.Action]++
		if p.Failed {
			failed++
		}
	}
	b.attr(id, "turn.calls", len(cx.Prior))
	b.attr(id, "turn.failed_calls", failed)
	for _, name := range sortedKeys(counts) {
		b.attr(id, "turn.count."+name, counts[name])
	}

	b.now(id, cx.Now)
}

func (b *builder) now(id string, t time.Time) {
	if !t.IsZero() {
		now := t.UTC()
		b.attr(id, "now.unix", now.Unix())
		b.attr(id, "now.hour", now.Hour())
		b.attr(id, "now.weekday", strings.ToLower(now.Weekday().String()))
	}
}

func (b *builder) attrIf(record, name, value string) {
	if value != "" {
		b.attr(record, name, value)
	}
}

// paramTypes maps each parameter to its effective JSON Schema type: the
// fragment's own "type" when it states one, the declared Type otherwise.
func paramTypes(params []Param) map[string]string {
	out := make(map[string]string, len(params))
	for _, p := range params {
		t := p.Type
		if p.Schema != "" {
			var frag struct {
				Type any `json:"type"`
			}
			if json.Unmarshal([]byte(p.Schema), &frag) == nil {
				if s, ok := frag.Type.(string); ok {
					t = s
				}
			}
		}
		out[p.Name] = t
	}
	return out
}

// typedArg restores the typed value the provider layer flattened into a
// string. A parameter declared as string stays a string even when it looks
// like a number, so "00123" keeps its leading zeros; an undeclared one is
// decoded when it parses as JSON and kept as text otherwise.
func typedArg(raw, typ string) any {
	if typ == "string" {
		return raw
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	if _, isString := v.(string); isString && typ == "" {
		// A quoted JSON string for an undeclared parameter: keep what was sent.
		return raw
	}
	return v
}

// parentID is a record's id as the integer a rule compares parent against.
func parentID(record string) any {
	if n, err := strconv.Atoi(record); err == nil {
		return n
	}
	return record
}

func hasObject(xs []any) bool {
	for _, x := range xs {
		if _, ok := x.(map[string]any); ok {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
