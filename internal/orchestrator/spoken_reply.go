package orchestrator

import (
	"context"
	"maps"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/provider"
)

// A turn the person spoke (actor.SpokenReply, set from a channel's inbound
// metadata["reply"] == "spoken") gets its answer read aloud. The model writes a
// short spoken version at the start of its reply to the user, between markers
// (prompts.OrchestratorSpokenReply, added to the per-round system segment in every round
// by roundSystem, so the cached prefix stays the same). Run takes it out
// of every response the moment it arrives (takeSpoken), so the checks on the
// response, what is stored and what is shown never see the markers. What a
// spoken block holds is speech only, shown only when a reply is nothing else
// or the block was never closed (splitSpoken). The spoken version of the
// final reply goes into the result's metadata and onto the stored reply (spokenMetadata), and a final
// reply without one is stored with spoken_missing and stays silent. The
// confirmation question is written by its own narrator, which in a spoken turn
// writes the question as it is asked aloud the same way
// (prompts.ConfirmationSpokenQuestion). Text no model wrote a spoken version for (a
// confirmation the narrator wrote without one, any other way a turn ends) is its own spoken version when it is short enough
// (speakAsIs; Run applies it to every result that carries neither key, and a
// reply it stores carries the same, storeReply). An error result is never read,
// like an error frame. Whatever is read goes
// through speakable: what a screen shows and an ear cannot take (lists, field
// changes, markdown) is never read. Spoken turns are not streamed: the spoken
// version must be out before anything is shown.

const (
	// SpokenMetadataKey carries the spoken version on the result and the stored reply.
	SpokenMetadataKey = "spoken"
	// SpokenMissingMetadataKey marks a stored reply that should have had a spoken version and had none.
	SpokenMissingMetadataKey = "spoken_missing"
	// InputMetadataKey with InputVoice marks a stored user turn the person spoke.
	InputMetadataKey = "input"
	InputVoice       = "voice"
	// ReplyMetadataKey with ReplySpoken asks for a spoken answer; a channel echoes it on the answer's frame.
	ReplyMetadataKey = "reply"
	ReplySpoken      = "spoken"

	spokenOpen  = "<spoken>"
	spokenClose = "</spoken>"
	// spokenLimit caps what is read aloud, in characters.
	spokenLimit = 400
)

// textScan finds the spoken markers of one text. It keeps where it found each
// one last, so a scan that moves on through the text searches it for each of
// them once, however many blocks the text holds: a search from scratch at every
// block would read the rest of the text again for a marker it does not hold.
type textScan struct {
	s     string
	found map[string][2]int // what -> {searched from, found at (-1: nowhere after)}
}

func newTextScan(s string) *textScan {
	return &textScan{s: s, found: make(map[string][2]int)}
}

// index is the position of the first what at or after from, or -1.
func (x *textScan) index(what string, from int) int {
	if f, ok := x.found[what]; ok && f[0] <= from && (f[1] < 0 || f[1] >= from) {
		return f[1]
	}
	at := strings.Index(x.s[from:], what)
	if at >= 0 {
		at += from
	}
	x.found[what] = [2]int{from, at}
	return at
}

// splitSpoken returns the first spoken version a response carries, the rest of
// the response, and the text the response shows. Every spoken block goes from
// rest with whatever it holds (a nested one, too, and one never closed up to
// the end of the response). A block never closed is no spoken version: its
// text is shown instead. An unpaired closing marker goes. Where a marker or
// block that went leaves two words touching, a space separates them. shown is
// rest plus an unclosed block's text, or the spoken version when both are
// empty.
func splitSpoken(response string) (spoken, rest, shown string) {
	x := newTextScan(response)
	var kept strings.Builder
	unclosed := ""
	cut := false
	keep := func(from, to int) {
		if cut && from < to {
			if touching(kept.String(), response[from:to]) {
				kept.WriteByte(' ')
			}
			cut = false
		}
		kept.WriteString(response[from:to])
	}
	for i := 0; i < len(response); {
		at, marker := x.next(i)
		if at < 0 {
			keep(i, len(response))
			break
		}
		keep(i, at)
		cut = true
		if marker == spokenClose { // unpaired
			i = at + len(spokenClose)
			continue
		}
		body, end, closed := x.spokenBlock(at)
		text := markers.Replace(body)
		switch {
		case !closed:
			unclosed = text
		case spoken == "":
			spoken = strings.TrimSpace(text)
		}
		i = end
	}
	rest = strings.TrimSpace(kept.String())
	if cut && touching(kept.String(), unclosed) {
		kept.WriteByte(' ')
	}
	if shown = strings.TrimSpace(kept.String() + unclosed); shown == "" {
		shown = spoken
	}
	return spoken, rest, shown
}

// touching reports whether a ends and b starts with a character other than
// space, so text cut from between them would join the two words.
func touching(a, b string) bool {
	last, _ := utf8.DecodeLastRuneInString(a)
	first, _ := utf8.DecodeRuneInString(b)
	return a != "" && b != "" && !unicode.IsSpace(last) && !unicode.IsSpace(first)
}

// spokenBlock returns the body of the spoken block that opens at at, where the
// response goes on after it, and whether it is closed: a nested block is part of
// it, and a block never closed runs to the end of the text.
func (x *textScan) spokenBlock(at int) (body string, end int, closed bool) {
	s := x.s
	depth := 0
	for i := at; ; {
		next, marker := x.next(i)
		switch {
		case next < 0:
			return s[at+len(spokenOpen):], len(s), false
		case marker == spokenOpen:
			depth++
			i = next + len(spokenOpen)
		default:
			if depth--; depth == 0 {
				return s[at+len(spokenOpen) : next], next + len(spokenClose), true
			}
			i = next + len(spokenClose)
		}
	}
}

// next finds the first spoken marker at or after from: its position and the
// marker. at is -1 when there is none.
func (x *textScan) next(from int) (at int, marker string) {
	at = -1
	for _, m := range []string{spokenOpen, spokenClose} {
		if j := x.index(m, from); j >= 0 && (at < 0 || j < at) {
			at, marker = j, m
		}
	}
	return at, marker
}

var markers = strings.NewReplacer(spokenOpen, "", spokenClose, "")

// takeSpoken takes the spoken version out of a model response in a spoken turn
// (splitSpoken): rest is the response's text beside its calls, shown what a
// response without calls shows. In any other turn the response stays as it is.
func takeSpoken(ctx context.Context, response string) (spoken, rest, shown string) {
	if !actor.SpokenReply(ctx) || (!strings.Contains(response, spokenOpen) && !strings.Contains(response, spokenClose)) {
		return "", response, response
	}
	return splitSpoken(response)
}

// spokenMetadata is the metadata of a final reply in a spoken turn: its spoken
// version, or spoken_missing when it had none or one too long to read. nil in
// any other turn.
func spokenMetadata(ctx context.Context, spoken string) map[string]string {
	return speakAsIs(ctx, spoken, nil)
}

// markUnspoken gives a spoken turn's result that carries neither key the
// treatment of text written without markers (speakAsIs): every way a turn can
// end — a cancellation, a fallback, a command — tells the channel what to read.
// An error result (type=error, e.g. a blocked guard or an empty message) gets
// neither: its client words it by error_code, and an error frame is not read.
func markUnspoken(ctx context.Context, result *RunResult) {
	if result == nil || !actor.SpokenReply(ctx) || result.Metadata["type"] == "error" {
		return
	}
	if _, ok := result.Metadata[SpokenMetadataKey]; ok {
		return
	}
	if _, ok := result.Metadata[SpokenMissingMetadataKey]; ok {
		return
	}
	result.Metadata = speakAsIs(ctx, result.Response, result.Metadata)
}

// speakAsIs adds to meta, in a spoken turn, what of the text can be read aloud
// (speakable) as its spoken version when it is short enough, or spoken_missing
// when it is not or nothing is left (cut in the middle of a sentence, it would
// say less than silence). meta comes back as is in any other turn.
func speakAsIs(ctx context.Context, text string, meta map[string]string) map[string]string {
	if !actor.SpokenReply(ctx) {
		return meta
	}
	out := make(map[string]string, len(meta)+1)
	maps.Copy(out, meta)
	text = speakable(text)
	if text != "" && len([]rune(text)) <= spokenLimit {
		out[SpokenMetadataKey] = text
	} else {
		out[SpokenMissingMetadataKey] = "true"
	}
	return out
}

var (
	speechHeading  = regexp.MustCompile(`^#{1,6}(\s|$)`)
	speechRule     = regexp.MustCompile(`^([-*_]\s*){3,}$`)
	speechBullet   = regexp.MustCompile(`^[-*+•]\s`)
	speechNumbered = regexp.MustCompile(`^\d+[.)]\s`)
	speechImage    = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	speechLink     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	speechAddress  = regexp.MustCompile(`(https?://|www\.)\S+`)
	speechIndented = regexp.MustCompile(`^( {4}|\t)`)
	speechFence    = regexp.MustCompile("^(`{3,}|~{3,})")
	// Emphasis marks touch a word on their inner side and no letter or digit on
	// their outer one; a lone "*" or "~" between spaces or digits is not one.
	speechOpening = regexp.MustCompile(`(^|[^\p{L}\p{N}*_~])(\*+|_+|~~)(\S)`)
	speechClosing = regexp.MustCompile(`(\S)(\*+|_+|~~)([^\p{L}\p{N}*_~]|$)`)
)

// speakable is what of a text written for a screen can be read aloud: the
// sentences, without their markdown (a link keeps its words, an identifier's
// underscores become spaces). A line that is structure rather than a sentence
// (a heading, a list item, a table row, a field change "field: old -> new",
// code, an indented line, which is code or belongs to a list) is left out whole,
// quoted or not: read aloud it is noise, and the person sees it in the chat. ""
// when nothing is left.
func speakable(text string) string {
	var lines []string
	fence := ""
	for _, raw := range strings.Split(text, "\n") {
		body := unquoted(raw)
		line := strings.TrimSpace(body)
		indented := speechIndented.MatchString(body)
		if mark := speechFence.FindString(line); mark != "" && !indented && (fence == "" || closesFence(line, mark, fence)) {
			if fence == "" {
				fence = mark
			} else {
				fence = ""
			}
			continue
		}
		if fence == "" && line != "" && !indented {
			lines = append(lines, line)
		}
	}
	numbered := 0
	for _, line := range lines {
		if speechNumbered.MatchString(line) {
			numbered++
		}
	}
	var kept []string
	for _, line := range lines {
		if !structural(line, numbered > 1) {
			kept = append(kept, plainWords(line))
		}
	}
	return strings.Join(strings.Fields(strings.Join(kept, " ")), " ")
}

// unquoted is the line without its blockquote marks (each ">" with one space
// after it), its own indentation kept.
func unquoted(line string) string {
	rest := strings.TrimLeft(line, " ")
	if !strings.HasPrefix(rest, ">") || len(line)-len(rest) > 3 {
		return line
	}
	for strings.HasPrefix(rest, ">") {
		rest = strings.TrimPrefix(rest[1:], " ")
	}
	return rest
}

// closesFence tells whether a fence line closes the open code block: the same
// character, at least as long, nothing after it.
func closesFence(line, mark, open string) bool {
	return mark[0] == open[0] && len(mark) >= len(open) && strings.TrimSpace(line[len(mark):]) == ""
}

// structural tells a line that is not a sentence. A numbered line is a list
// item only when the text has another (inList), so "1. Januar ..." stays a sentence.
func structural(line string, inList bool) bool {
	return strings.Contains(line, "|") || strings.Contains(line, "->") || strings.Contains(line, "→") ||
		speechHeading.MatchString(line) || speechRule.MatchString(line) || speechBullet.MatchString(line) ||
		(inList && speechNumbered.MatchString(line))
}

func plainWords(line string) string {
	line = speechImage.ReplaceAllString(line, "")
	line = speechLink.ReplaceAllString(line, "$1")
	line = speechAddress.ReplaceAllString(line, "")
	line = strings.ReplaceAll(line, "`", "")
	line = speechOpening.ReplaceAllString(line, "$1$3")
	line = speechClosing.ReplaceAllString(line, "$1$3")
	return strings.ReplaceAll(line, "_", " ")
}

// voiceInputMetadata marks a user turn the person spoke; extra (a confirmation
// reply's own metadata) is kept. extra comes back as is in any other turn.
func voiceInputMetadata(ctx context.Context, extra map[string]string) map[string]string {
	if !actor.SpokenReply(ctx) {
		return extra
	}
	meta := map[string]string{InputMetadataKey: InputVoice}
	maps.Copy(meta, extra)
	return meta
}

// resumedSpoken gives a re-emitted confirmation (PendingConfirmationFrame) the
// reply=spoken its live frame carried as the echo of the spoken message: a
// client answers it aloud, whichever button is pressed.
func resumedSpoken(meta map[string]string, spoken bool) map[string]string {
	if spoken {
		meta[ReplyMetadataKey] = ReplySpoken
	}
	return meta
}

// storeReply stores the result's text as the turn's reply and, in a spoken turn,
// gives the stored row and the result the same spoken version (spokenMetadata),
// so a reloaded transcript says what the live answer said.
func storeReply(ctx context.Context, sessions SessionStoreInterface, sessionID string, result *RunResult) {
	meta := spokenMetadata(ctx, result.Response)
	mergeMetadata(result, meta)
	_ = sessions.AddMessageWithMetadata(sessionID, provider.Message{Role: provider.RoleAssistant, Content: result.Response}, meta)
}

// mergeMetadata adds extra to the result's metadata.
func mergeMetadata(result *RunResult, extra map[string]string) {
	if len(extra) == 0 {
		return
	}
	if result.Metadata == nil {
		result.Metadata = make(map[string]string, len(extra))
	}
	maps.Copy(result.Metadata, extra)
}
