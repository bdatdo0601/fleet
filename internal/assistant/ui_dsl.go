package assistant

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

type uiGraphBuilder struct {
	components []any
	dataModel  map[string]any
	nextID     int
	compInputs map[string][]string
}

func newUIGraphBuilder() *uiGraphBuilder {
	return &uiGraphBuilder{
		dataModel:  map[string]any{},
		compInputs: map[string][]string{},
	}
}

func (b *uiGraphBuilder) add(component string, props map[string]any, fieldNames ...string) string {
	b.nextID++
	id := fmt.Sprintf("c%d", b.nextID)
	comp := map[string]any{
		"id":        id,
		"component": component,
	}
	maps.Copy(comp, props)
	b.components = append(b.components, comp)
	if len(fieldNames) > 0 {
		b.compInputs[id] = append([]string(nil), fieldNames...)
	}
	return id
}

func (b *uiGraphBuilder) addColumn(children []string) string {
	return b.add("Column", map[string]any{"children": stringSliceToAny(children)})
}

func (b *uiGraphBuilder) addRow(children []string) string {
	return b.add("Row", map[string]any{"children": stringSliceToAny(children)})
}

func (b *uiGraphBuilder) addCard(title, tone string, children []string) string {
	inner := children
	if strings.TrimSpace(title) != "" {
		hdr := b.add("Text", map[string]any{"text": title, "variant": "h4"})
		inner = append([]string{hdr}, children...)
	}
	var childID string
	if len(inner) == 1 {
		childID = inner[0]
	} else {
		childID = b.addColumn(inner)
	}
	props := map[string]any{"child": childID}
	if strings.TrimSpace(tone) != "" {
		props["tone"] = strings.TrimSpace(tone)
	}
	return b.add("Card", props)
}

func (b *uiGraphBuilder) collectFields(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(id string)
	walk = func(id string) {
		for _, f := range b.compInputs[id] {
			if f != "" && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
		for _, raw := range b.components {
			comp, _ := raw.(map[string]any)
			if comp == nil || strArg(comp, "id") != id {
				continue
			}
			if c := strArg(comp, "child"); c != "" {
				walk(c)
			}
			if ch, ok := comp["children"].([]any); ok {
				for _, item := range ch {
					if cid, ok := item.(string); ok {
						walk(cid)
					}
				}
			}
			if tabs, ok := comp["tabItems"].([]any); ok {
				for _, item := range tabs {
					if tabMap, ok := item.(map[string]any); ok {
						if cid := strArg(tabMap, "child"); cid != "" {
							walk(cid)
						}
					}
				}
			}
		}
	}
	for _, id := range ids {
		walk(id)
	}
	return out
}

func (b *uiGraphBuilder) buildSurface(rootID, title, summary string) (WidgetPayload, error) {
	args := map[string]any{
		"title":      title,
		"summary":    summary,
		"root":       rootID,
		"components": b.components,
	}
	if len(b.dataModel) > 0 {
		args["data_model"] = b.dataModel
	}
	return buildRenderA2UIPayload(args)
}

func stringSliceToAny(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeFieldSlug(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "/"))
	s = strings.ReplaceAll(s, " ", "_")
	return s
}

func bindFieldActionContext(fields []string) map[string]any {
	ctx := make(map[string]any, len(fields))
	for _, f := range fields {
		ctx[f] = map[string]any{"path": "/" + f}
	}
	return ctx
}

func buildActionButtonsRow(b *uiGraphBuilder, rawActions []any) (string, bool) {
	var btnIDs []string
	for _, raw := range rawActions {
		actMap, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		label := firstNonEmptyString(actMap, "label", "title", "text")
		prompt := firstNonEmptyString(actMap, "prompt", "value", "message")
		if label == "" && prompt == "" {
			continue
		}
		props := map[string]any{
			"label":   cmp.Or(label, truncateText(prompt, 40)),
			"variant": cmp.Or(strArg(actMap, "variant"), "secondary"),
			"action":  map[string]any{"prompt": cmp.Or(prompt, label)},
		}
		btnIDs = append(btnIDs, b.add("Button", props))
	}
	if len(btnIDs) == 0 {
		return "", false
	}
	return b.addRow(btnIDs), true
}

func buildAskFormPayload(args map[string]any) (WidgetPayload, error) {
	title := strArg(args, "title")
	if title == "" {
		return WidgetPayload{}, newErr("ask_form requires a non-empty title", http.StatusBadRequest)
	}
	rawFields, ok := args["fields"].([]any)
	if !ok || len(rawFields) == 0 {
		return WidgetPayload{}, newErr("ask_form requires a non-empty fields array", http.StatusBadRequest)
	}
	b := newUIGraphBuilder()
	var children []string
	if desc := strArg(args, "description"); desc != "" {
		children = append(children, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	var fieldNames []string
	for i, item := range rawFields {
		fm, ok := item.(map[string]any)
		if !ok {
			return WidgetPayload{}, newErr(fmt.Sprintf("ask_form fields[%d] must be an object", i), http.StatusBadRequest)
		}
		cid, name, err := compileFormFieldMap(b, fm, i)
		if err != nil {
			return WidgetPayload{}, err
		}
		children = append(children, cid)
		fieldNames = append(fieldNames, name)
	}
	actionName := cmp.Or(strArg(args, "action_name"), "form_submit")
	submitLabel := cmp.Or(strArg(args, "submit_label"), "Submit")
	submitID := b.add("Button", map[string]any{
		"label":   submitLabel,
		"variant": "primary",
		"action": map[string]any{
			"event": map[string]any{
				"name":    actionName,
				"context": bindFieldActionContext(fieldNames),
			},
		},
	})
	btnRow := []string{submitID}
	if cancelLabel := strArg(args, "cancel_label"); cancelLabel != "" {
		btnRow = append(btnRow, b.add("Button", map[string]any{
			"label":   cancelLabel,
			"variant": "ghost",
			"action":  map[string]any{"prompt": cancelLabel},
		}))
	}
	children = append(children, b.addRow(btnRow))
	rootID := b.addCard(title, "", children)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d fields)", title, len(fieldNames)))
	return b.buildSurface(rootID, title, summary)
}

func compileFormFieldMap(b *uiGraphBuilder, fm map[string]any, idx int) (string, string, error) {
	name := normalizeFieldSlug(firstNonEmptyString(fm, "name", "id", "key"))
	if name == "" {
		return "", "", newErr(fmt.Sprintf("ask_form fields[%d] requires a non-empty name", idx), http.StatusBadRequest)
	}
	label := cmp.Or(strArg(fm, "label"), name)
	ftype := strings.ToLower(cmp.Or(strArg(fm, "type"), "text"))
	ftype = strings.ReplaceAll(ftype, "-", "_")
	ptr := map[string]any{"path": "/" + name}

	switch ftype {
	case "text", "short_text", "string", "textarea", "long_text", "number", "int", "float", "password", "secret":
		variant := "shortText"
		switch ftype {
		case "textarea", "long_text":
			variant = "longText"
		case "number", "int", "float":
			variant = "number"
		case "password", "secret":
			variant = "obscured"
		}
		setFieldDefault(b.dataModel, name, fm["default"], "")
		props := map[string]any{"label": label, "value": ptr, "variant": variant}
		if ph := strArg(fm, "placeholder"); ph != "" {
			props["placeholder"] = ph
		}
		if rows := intArg(fm, "rows", 0); rows > 0 && variant == "longText" {
			props["rows"] = rows
		}
		return b.add("TextField", props, name), name, nil

	case "select", "choice", "radio", "multiselect", "multi_select", "choices":
		opts, ok := fm["options"].([]any)
		if !ok || len(opts) == 0 {
			return "", "", newErr(fmt.Sprintf("ask_form field %q (%s) requires non-empty options", name, ftype), http.StatusBadRequest)
		}
		multi := ftype == "multiselect" || ftype == "multi_select" || ftype == "choices"
		variant := "singleSelection"
		var fallback any = ""
		if multi {
			variant = "multipleSelection"
			fallback = []any{}
		}
		setFieldDefault(b.dataModel, name, fm["default"], fallback)
		return b.add("ChoicePicker", map[string]any{
			"label":    label,
			"options":  opts,
			"value":    ptr,
			"variant":  variant,
			"multiple": multi,
		}, name), name, nil

	case "checkbox", "bool", "boolean", "toggle":
		setFieldDefault(b.dataModel, name, fm["default"], false)
		return b.add("CheckBox", map[string]any{"label": label, "value": ptr}, name), name, nil

	case "slider", "range":
		minVal := numOrDefault(fm["min"], 0)
		maxVal := numOrDefault(fm["max"], 100)
		stepVal := numOrDefault(fm["step"], 1)
		setFieldDefault(b.dataModel, name, fm["default"], minVal)
		return b.add("Slider", map[string]any{
			"label": label,
			"value": ptr,
			"min":   minVal,
			"max":   maxVal,
			"step":  stepVal,
		}, name), name, nil

	case "date", "time", "datetime":
		setFieldDefault(b.dataModel, name, fm["default"], "")
		return b.add("DateTimeInput", map[string]any{
			"label":      label,
			"value":      ptr,
			"enableDate": ftype != "time",
			"enableTime": ftype == "time" || ftype == "datetime",
		}, name), name, nil

	default:
		return "", "", newErr(fmt.Sprintf("unsupported ask_form field type %q on %q", ftype, name), http.StatusBadRequest)
	}
}

func setFieldDefault(dm map[string]any, name string, rawDefault, fallback any) {
	if rawDefault != nil {
		dm[name] = rawDefault
		return
	}
	dm[name] = fallback
}

func numOrDefault(raw any, fallback float64) float64 {
	switch v := raw.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return fallback
	}
}

func buildRenderTablePayload(args map[string]any) (WidgetPayload, error) {
	cols, ok := args["columns"].([]any)
	if !ok || len(cols) == 0 {
		return WidgetPayload{}, newErr("render_table requires a non-empty columns array", http.StatusBadRequest)
	}
	rows, _ := args["rows"].([]any)
	if rows == nil {
		rows = []any{}
	}
	title := cmp.Or(strArg(args, "title"), "Table")
	b := newUIGraphBuilder()
	var children []string
	if desc := strArg(args, "description"); desc != "" {
		children = append(children, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	tblProps := map[string]any{"columns": cols, "rows": rows}
	if rowPrompt := strArg(args, "row_action_prompt"); rowPrompt != "" {
		tblProps["rowAction"] = map[string]any{"prompt": rowPrompt}
	}
	children = append(children, b.add("Table", tblProps))
	if rawActions, ok := args["actions"].([]any); ok {
		if rowID, hasRow := buildActionButtonsRow(b, rawActions); hasRow {
			children = append(children, rowID)
		}
	}
	rootID := b.addCard(title, "", children)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d rows)", title, len(rows)))
	return b.buildSurface(rootID, title, summary)
}

func buildRenderDashboardPayload(args map[string]any) (WidgetPayload, error) {
	rawMetrics, _ := args["metrics"].([]any)
	rawSections, _ := args["sections"].([]any)
	if len(rawMetrics) == 0 && len(rawSections) == 0 {
		return WidgetPayload{}, newErr("render_dashboard requires metrics or sections", http.StatusBadRequest)
	}
	title := cmp.Or(strArg(args, "title"), "Dashboard")
	b := newUIGraphBuilder()
	var rootChildren []string
	if desc := strArg(args, "description"); desc != "" {
		rootChildren = append(rootChildren, b.add("Text", map[string]any{"text": desc, "variant": "caption", "markdown": true}))
	}
	if len(rawMetrics) > 0 {
		var metricIDs []string
		for _, item := range rawMetrics {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			props := map[string]any{
				"label": strArg(m, "label"),
				"value": cmp.Or(m["value"], any("")),
			}
			if d := strArg(m, "delta"); d != "" {
				props["delta"] = d
			}
			if t := strArg(m, "tone"); t != "" {
				props["tone"] = t
			}
			metricIDs = append(metricIDs, b.add("Metric", props))
		}
		if len(metricIDs) > 0 {
			rootChildren = append(rootChildren, b.addRow(metricIDs))
		}
	}
	if len(rawSections) > 0 {
		secNode := buildDashboardSections(b, rawSections, boolArg(args, "tabs"))
		if secNode != "" {
			rootChildren = append(rootChildren, secNode)
		}
	}
	if rawActions, ok := args["actions"].([]any); ok {
		if rowID, hasRow := buildActionButtonsRow(b, rawActions); hasRow {
			rootChildren = append(rootChildren, rowID)
		}
	}
	rootID := b.addColumn(rootChildren)
	summary := cmp.Or(strArg(args, "summary"), fmt.Sprintf("%s (%d metrics, %d sections)", title, len(rawMetrics), len(rawSections)))
	return b.buildSurface(rootID, title, summary)
}

func buildDashboardSectionBody(b *uiGraphBuilder, sec map[string]any) string {
	var bodyChildren []string
	if badges, ok := sec["badges"].([]any); ok && len(badges) > 0 {
		if row := buildBadgeRow(b, badges); row != "" {
			bodyChildren = append(bodyChildren, row)
		}
	}
	if md := firstNonEmptyString(sec, "markdown", "text", "body"); md != "" {
		bodyChildren = append(bodyChildren, b.add("Text", map[string]any{"text": md, "markdown": true}))
	}
	if items, ok := sec["items"]; ok && items != nil {
		bodyChildren = append(bodyChildren, b.add("KeyValue", map[string]any{"items": items}))
	}
	if tbl, ok := sec["table"].(map[string]any); ok {
		if cols, ok := tbl["columns"].([]any); ok && len(cols) > 0 {
			rows, _ := tbl["rows"].([]any)
			if rows == nil {
				rows = []any{}
			}
			bodyChildren = append(bodyChildren, b.add("Table", map[string]any{"columns": cols, "rows": rows}))
		}
	}
	if len(bodyChildren) == 0 {
		return ""
	}
	return b.addColumn(bodyChildren)
}

func buildBadgeRow(b *uiGraphBuilder, badges []any) string {
	var badgeIDs []string
	for _, rawBadge := range badges {
		switch bv := rawBadge.(type) {
		case string:
			badgeIDs = append(badgeIDs, b.add("Badge", map[string]any{"text": bv}))
		case map[string]any:
			badgeIDs = append(badgeIDs, b.add("Badge", map[string]any{
				"text": cmp.Or(strArg(bv, "text"), strArg(bv, "label")),
				"tone": strArg(bv, "tone"),
			}))
		}
	}
	if len(badgeIDs) == 0 {
		return ""
	}
	return b.addRow(badgeIDs)
}

func buildDashboardSections(b *uiGraphBuilder, rawSections []any, useTabs bool) string {
	type builtSec struct {
		title string
		tone  string
		body  string
	}
	var sections []builtSec
	for i, item := range rawSections {
		sec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		bodyID := buildDashboardSectionBody(b, sec)
		if bodyID == "" {
			continue
		}
		secTitle := cmp.Or(strArg(sec, "title"), fmt.Sprintf("Section %d", i+1))
		sections = append(sections, builtSec{title: secTitle, tone: strArg(sec, "tone"), body: bodyID})
	}
	if len(sections) == 0 {
		return ""
	}
	if useTabs && len(sections) >= 2 {
		tabItems := make([]any, 0, len(sections))
		for _, s := range sections {
			tabItems = append(tabItems, map[string]any{"title": s.title, "child": s.body})
		}
		return b.add("Tabs", map[string]any{"tabItems": tabItems})
	}
	cardIDs := make([]string, 0, len(sections))
	for _, s := range sections {
		cardIDs = append(cardIDs, b.addCard(s.title, s.tone, []string{s.body}))
	}
	if len(cardIDs) == 1 {
		return cardIDs[0]
	}
	return b.addColumn(cardIDs)
}

// --- OpenUI-style compact DSL tokenizer, parser, and compiler ---

type dslTokKind int

const (
	dslTokEOF dslTokKind = iota
	dslTokNewline
	dslTokIdent
	dslTokString
	dslTokNumber
	dslTokLParen
	dslTokRParen
	dslTokLBracket
	dslTokRBracket
	dslTokLBrace
	dslTokRBrace
	dslTokComma
	dslTokColon
	dslTokEqual
	dslTokSemi
)

type dslToken struct {
	kind dslTokKind
	val  string
	line int
}

func tokenizeUIDSL(src string) ([]dslToken, error) {
	var toks []dslToken
	line := 1
	i := 0
	for i < len(src) {
		tok, nextI, nextLine, emit, err := scanDSLStep(src, i, line)
		if err != nil {
			return nil, err
		}
		if emit {
			toks = append(toks, tok)
		}
		i = nextI
		line = nextLine
	}
	toks = append(toks, dslToken{kind: dslTokEOF, line: line})
	return toks, nil
}

func isDSLNumberStart(src string, i int) bool {
	ch := src[i]
	if ch >= '0' && ch <= '9' {
		return true
	}
	return ch == '-' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9'
}

func isDSLCommentStart(src string, i int) bool {
	return src[i] == '#' || (src[i] == '/' && i+1 < len(src) && src[i+1] == '/')
}

func scanDSLStep(src string, i, line int) (dslToken, int, int, bool, error) {
	ch := src[i]
	switch {
	case ch == ' ' || ch == '\t' || ch == '\r':
		return dslToken{}, i + 1, line, false, nil
	case ch == '\n':
		return dslToken{kind: dslTokNewline, line: line}, i + 1, line + 1, true, nil
	case isDSLCommentStart(src, i):
		for i < len(src) && src[i] != '\n' {
			i++
		}
		return dslToken{}, i, line, false, nil
	case ch == '"' || ch == '\'':
		str, nextI, err := scanDSLString(src, i, line)
		if err != nil {
			return dslToken{}, 0, line, false, err
		}
		return dslToken{kind: dslTokString, val: str, line: line}, nextI, line, true, nil
	}
	if punct, ok := dslPunctToken(ch, line); ok {
		return punct, i + 1, line, true, nil
	}
	if isDSLNumberStart(src, i) {
		num, nextI := scanDSLNumber(src, i)
		return dslToken{kind: dslTokNumber, val: num, line: line}, nextI, line, true, nil
	}
	if isDSLIdentStart(ch) {
		j := i + 1
		for j < len(src) && isDSLIdentCont(src[j]) {
			j++
		}
		return dslToken{kind: dslTokIdent, val: src[i:j], line: line}, j, line, true, nil
	}
	return dslToken{}, 0, line, false, newErr(fmt.Sprintf("unexpected character %q in UI DSL on line %d", ch, line), http.StatusBadRequest)
}

func dslPunctToken(ch byte, line int) (dslToken, bool) {
	switch ch {
	case '(':
		return dslToken{kind: dslTokLParen, line: line}, true
	case ')':
		return dslToken{kind: dslTokRParen, line: line}, true
	case '[':
		return dslToken{kind: dslTokLBracket, line: line}, true
	case ']':
		return dslToken{kind: dslTokRBracket, line: line}, true
	case '{':
		return dslToken{kind: dslTokLBrace, line: line}, true
	case '}':
		return dslToken{kind: dslTokRBrace, line: line}, true
	case ',':
		return dslToken{kind: dslTokComma, line: line}, true
	case ':':
		return dslToken{kind: dslTokColon, line: line}, true
	case '=':
		return dslToken{kind: dslTokEqual, line: line}, true
	case ';':
		return dslToken{kind: dslTokSemi, line: line}, true
	default:
		return dslToken{}, false
	}
}

func scanDSLString(src string, start, line int) (string, int, error) {
	quote := src[start]
	var out strings.Builder
	i := start + 1
	for i < len(src) {
		ch := src[i]
		if ch == quote {
			return out.String(), i + 1, nil
		}
		if ch == '\\' && i+1 < len(src) {
			i++
			switch src[i] {
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case '\\', '"', '\'':
				out.WriteByte(src[i])
			default:
				out.WriteByte(src[i])
			}
			i++
			continue
		}
		if ch == '\n' {
			return "", 0, newErr(fmt.Sprintf("unterminated string literal in UI DSL on line %d", line), http.StatusBadRequest)
		}
		out.WriteByte(ch)
		i++
	}
	return "", 0, newErr(fmt.Sprintf("unterminated string literal in UI DSL on line %d", line), http.StatusBadRequest)
}

func scanDSLNumber(src string, start int) (string, int) {
	i := start
	if src[i] == '-' {
		i++
	}
	for i < len(src) && src[i] >= '0' && src[i] <= '9' {
		i++
	}
	if i < len(src) && src[i] == '.' {
		i++
		for i < len(src) && src[i] >= '0' && src[i] <= '9' {
			i++
		}
	}
	return src[start:i], i
}

func isDSLIdentStart(ch byte) bool {
	return unicode.IsLetter(rune(ch)) || ch == '_'
}

func isDSLIdentCont(ch byte) bool {
	return isDSLIdentStart(ch) || (ch >= '0' && ch <= '9') || ch == '-'
}

type dslParser struct {
	toks []dslToken
	pos  int
}

type dslStmt struct {
	assign string
	expr   dslExpr
}

type dslExpr interface {
	isDSLExpr()
}

type (
	dslLiteralExpr struct{ val any }
	dslIdentExpr   struct{ name string }
	dslListExpr    struct{ items []dslExpr }
	dslMapExpr     struct{ entries []dslMapEntry }
	dslMapEntry    struct {
		key string
		val dslExpr
	}
)

type dslCallExpr struct {
	name  string
	pos   []dslExpr
	named []dslMapEntry
}

func (dslLiteralExpr) isDSLExpr() {}
func (dslIdentExpr) isDSLExpr()   {}
func (dslListExpr) isDSLExpr()    {}
func (dslMapExpr) isDSLExpr()     {}
func (dslCallExpr) isDSLExpr()    {}

func (p *dslParser) peek() dslToken {
	if p.pos >= len(p.toks) {
		return dslToken{kind: dslTokEOF}
	}
	return p.toks[p.pos]
}

func (p *dslParser) peekAt(offset int) dslToken {
	if p.pos+offset >= len(p.toks) {
		return dslToken{kind: dslTokEOF}
	}
	return p.toks[p.pos+offset]
}

func (p *dslParser) next() dslToken {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *dslParser) skipSep() {
	for {
		k := p.peek().kind
		if k == dslTokNewline || k == dslTokSemi {
			p.pos++
			continue
		}
		return
	}
}

func (p *dslParser) parseProgram() ([]dslStmt, error) {
	var stmts []dslStmt
	for {
		p.skipSep()
		if p.peek().kind == dslTokEOF {
			break
		}
		var assign string
		if p.peek().kind == dslTokIdent && p.peekAt(1).kind == dslTokEqual {
			assign = p.next().val
			p.next()
		}
		expr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, dslStmt{assign: assign, expr: expr})
		if p.peek().kind != dslTokEOF && p.peek().kind != dslTokNewline && p.peek().kind != dslTokSemi {
			return nil, newErr(fmt.Sprintf("unexpected token %q on line %d in UI DSL", p.peek().val, p.peek().line), http.StatusBadRequest)
		}
	}
	return stmts, nil
}

func (p *dslParser) parseExpr() (dslExpr, error) {
	tok := p.peek()
	switch tok.kind {
	case dslTokString:
		p.next()
		return dslLiteralExpr{val: tok.val}, nil
	case dslTokNumber:
		p.next()
		f, err := strconv.ParseFloat(tok.val, 64)
		if err != nil {
			return nil, newErr(fmt.Sprintf("invalid number %q on line %d", tok.val, tok.line), http.StatusBadRequest)
		}
		return dslLiteralExpr{val: f}, nil
	case dslTokLBracket:
		return p.parseList()
	case dslTokLBrace:
		return p.parseMap()
	case dslTokIdent:
		p.next()
		if p.peek().kind == dslTokLParen {
			return p.parseCall(tok.val)
		}
		switch tok.val {
		case "true":
			return dslLiteralExpr{val: true}, nil
		case "false":
			return dslLiteralExpr{val: false}, nil
		case "null", "nil":
			return dslLiteralExpr{val: nil}, nil
		default:
			return dslIdentExpr{name: tok.val}, nil
		}
	default:
		return nil, newErr(fmt.Sprintf("unexpected token on line %d in UI DSL", tok.line), http.StatusBadRequest)
	}
}

func (p *dslParser) parseList() (dslExpr, error) {
	p.next() // [
	var items []dslExpr
	for {
		p.skipSep()
		if p.peek().kind == dslTokRBracket {
			p.next()
			return dslListExpr{items: items}, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr("unterminated list '[' in UI DSL", http.StatusBadRequest)
		}
		expr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		items = append(items, expr)
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}

func (p *dslParser) parseMap() (dslExpr, error) {
	p.next() // {
	var entries []dslMapEntry
	for {
		p.skipSep()
		if p.peek().kind == dslTokRBrace {
			p.next()
			return dslMapExpr{entries: entries}, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr("unterminated map '{' in UI DSL", http.StatusBadRequest)
		}
		kt := p.next()
		if kt.kind != dslTokString && kt.kind != dslTokIdent {
			return nil, newErr(fmt.Sprintf("expected map key on line %d in UI DSL", kt.line), http.StatusBadRequest)
		}
		if p.peek().kind != dslTokColon {
			return nil, newErr(fmt.Sprintf("expected ':' after map key %q on line %d", kt.val, kt.line), http.StatusBadRequest)
		}
		p.next()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		entries = append(entries, dslMapEntry{key: kt.val, val: val})
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}

func (p *dslParser) parseCall(name string) (dslExpr, error) {
	p.next() // (
	call := dslCallExpr{name: name}
	for {
		p.skipSep()
		if p.peek().kind == dslTokRParen {
			p.next()
			return call, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr(fmt.Sprintf("unterminated call %s(...) in UI DSL", name), http.StatusBadRequest)
		}
		if p.peek().kind == dslTokIdent && p.peekAt(1).kind == dslTokEqual {
			k := p.next().val
			p.next() // =
			val, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			call.named = append(call.named, dslMapEntry{key: k, val: val})
		} else {
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			call.pos = append(call.pos, arg)
		}
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}

type dslCompiler struct {
	b    *uiGraphBuilder
	vars map[string]any
}

type dslTabSpec struct {
	title string
	child string
}

func compileUIDSL(dsl, title, summary string) (WidgetPayload, error) {
	trimmed := strings.TrimSpace(dsl)
	if trimmed == "" {
		return WidgetPayload{}, newErr("UI DSL source is empty", http.StatusBadRequest)
	}
	toks, err := tokenizeUIDSL(trimmed)
	if err != nil {
		return WidgetPayload{}, err
	}
	stmts, err := (&dslParser{toks: toks}).parseProgram()
	if err != nil {
		return WidgetPayload{}, err
	}
	if len(stmts) == 0 {
		return WidgetPayload{}, newErr("UI DSL produced no statements", http.StatusBadRequest)
	}
	c := &dslCompiler{
		b:    newUIGraphBuilder(),
		vars: map[string]any{},
	}
	var lastVal any
	for _, st := range stmts {
		val, eErr := c.eval(st.expr)
		if eErr != nil {
			return WidgetPayload{}, eErr
		}
		if st.assign != "" {
			c.vars[st.assign] = val
		}
		lastVal = val
	}
	if rootVal, ok := c.vars["root"]; ok {
		lastVal = rootVal
	}
	rootID, ok := lastVal.(string)
	if !ok || strings.TrimSpace(rootID) == "" {
		return WidgetPayload{}, newErr("UI DSL root expression must resolve to a component", http.StatusBadRequest)
	}
	return c.b.buildSurface(rootID, cmp.Or(title, "Interactive View"), summary)
}

func (c *dslCompiler) eval(expr dslExpr) (any, error) {
	switch e := expr.(type) {
	case dslLiteralExpr:
		return e.val, nil
	case dslIdentExpr:
		if v, ok := c.vars[e.name]; ok {
			return v, nil
		}
		return nil, newErr(fmt.Sprintf("undefined identifier %q in UI DSL", e.name), http.StatusBadRequest)
	case dslListExpr:
		out := make([]any, 0, len(e.items))
		for _, item := range e.items {
			v, err := c.eval(item)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case dslMapExpr:
		out := make(map[string]any, len(e.entries))
		for _, ent := range e.entries {
			v, err := c.eval(ent.val)
			if err != nil {
				return nil, err
			}
			out[ent.key] = v
		}
		return out, nil
	case dslCallExpr:
		return c.evalCall(e)
	default:
		return nil, newErr("unsupported UI DSL expression", http.StatusBadRequest)
	}
}

func (c *dslCompiler) evalCall(call dslCallExpr) (any, error) {
	pos := make([]any, 0, len(call.pos))
	for _, arg := range call.pos {
		v, err := c.eval(arg)
		if err != nil {
			return nil, err
		}
		pos = append(pos, v)
	}
	named := make(map[string]any, len(call.named))
	for _, arg := range call.named {
		v, err := c.eval(arg.val)
		if err != nil {
			return nil, err
		}
		named[strings.ToLower(arg.key)] = v
	}
	key := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(call.name), "-", "_"))
	return c.buildComponent(key, pos, named)
}

func (c *dslCompiler) buildComponent(name string, pos []any, named map[string]any) (any, error) {
	switch name {
	case "column", "row":
		return c.buildContainer(name, pos, named)
	case "card":
		return c.buildCard(pos, named)
	case "tab":
		return c.buildTab(pos, named)
	case "tabs":
		return c.buildTabs(pos, named)
	case "divider":
		return c.b.add("Divider", map[string]any{}), nil
	case "text":
		return c.buildText(pos, named), nil
	case "badge":
		return c.buildBadge(pos, named), nil
	case "metric":
		return c.buildMetric(pos, named), nil
	case "keyvalue", "key_value":
		return c.buildKeyValue(pos, named)
	case "table":
		return c.buildTable(pos, named)
	case "textfield", "text_field", "textarea", "text_area":
		return c.buildTextField(name, pos, named)
	case "select", "multiselect", "multi_select", "choicepicker", "choice_picker":
		return c.buildChoicePicker(name, pos, named)
	case "checkbox", "check_box":
		return c.buildCheckBox(pos, named)
	case "slider":
		return c.buildSlider(pos, named)
	case "dateinput", "date_input", "datetimeinput", "date_time_input":
		return c.buildDateInput(name, pos, named)
	case "button":
		return c.buildButton(pos, named)
	case "form":
		return c.buildForm(pos, named)
	default:
		return nil, newErr(fmt.Sprintf("unsupported UI DSL component %q", name), http.StatusBadRequest)
	}
}

func dslPosOrNamed(pos []any, idx int, named map[string]any, keys ...string) any {
	if idx >= 0 && idx < len(pos) {
		return pos[idx]
	}
	for _, k := range keys {
		if v, ok := named[k]; ok {
			return v
		}
	}
	return nil
}

func dslStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func dslChildList(raw any) ([]string, error) {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, newErr("empty child component ID in UI DSL", http.StatusBadRequest)
		}
		return []string{v}, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, newErr("children list must contain component expressions", http.StatusBadRequest)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, newErr("expected component or list of components in UI DSL", http.StatusBadRequest)
	}
}

func (c *dslCompiler) buildContainer(name string, pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "children")
	if raw == nil && len(pos) > 1 {
		raw = pos
	}
	children, err := dslChildList(raw)
	if err != nil {
		return "", err
	}
	if name == "row" {
		return c.b.addRow(children), nil
	}
	return c.b.addColumn(children), nil
}

func (c *dslCompiler) buildCard(pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "children", "child")
	if raw == nil {
		return "", newErr("Card requires child components", http.StatusBadRequest)
	}
	children, err := dslChildList(raw)
	if err != nil {
		return "", err
	}
	return c.b.addCard(dslStr(named["title"]), dslStr(named["tone"]), children), nil
}

func (c *dslCompiler) buildTab(pos []any, named map[string]any) (dslTabSpec, error) {
	tabTitle := dslStr(dslPosOrNamed(pos, 0, named, "title", "label"))
	rawChild := dslPosOrNamed(pos, 1, named, "child", "children")
	if tabTitle == "" || rawChild == nil {
		return dslTabSpec{}, newErr("Tab(title, child) requires a title and child", http.StatusBadRequest)
	}
	children, err := dslChildList(rawChild)
	if err != nil {
		return dslTabSpec{}, err
	}
	childID := children[0]
	if len(children) > 1 {
		childID = c.b.addColumn(children)
	}
	return dslTabSpec{title: tabTitle, child: childID}, nil
}

func (c *dslCompiler) buildTabs(pos []any, named map[string]any) (string, error) {
	raw := dslPosOrNamed(pos, 0, named, "tabs", "tabitems")
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return "", newErr("Tabs([...]) requires a non-empty list of Tab(...)", http.StatusBadRequest)
	}
	tabItems := make([]any, 0, len(list))
	for _, item := range list {
		tab, ok := item.(dslTabSpec)
		if !ok {
			return "", newErr("Tabs items must be created with Tab(title, child)", http.StatusBadRequest)
		}
		tabItems = append(tabItems, map[string]any{"title": tab.title, "child": tab.child})
	}
	return c.b.add("Tabs", map[string]any{"tabItems": tabItems}), nil
}

func (c *dslCompiler) buildText(pos []any, named map[string]any) string {
	txt := dslStr(dslPosOrNamed(pos, 0, named, "text"))
	props := map[string]any{"text": txt}
	if v := dslStr(dslPosOrNamed(pos, 1, named, "variant")); v != "" {
		props["variant"] = v
	}
	if md, ok := named["markdown"].(bool); ok {
		props["markdown"] = md
	}
	return c.b.add("Text", props)
}

func (c *dslCompiler) buildBadge(pos []any, named map[string]any) string {
	txt := dslStr(dslPosOrNamed(pos, 0, named, "text", "label"))
	props := map[string]any{"text": txt}
	if tone := dslStr(dslPosOrNamed(pos, 1, named, "tone")); tone != "" {
		props["tone"] = tone
	}
	return c.b.add("Badge", props)
}

func (c *dslCompiler) buildMetric(pos []any, named map[string]any) string {
	props := map[string]any{
		"label": dslStr(dslPosOrNamed(pos, 0, named, "label")),
		"value": cmp.Or(dslPosOrNamed(pos, 1, named, "value"), any("")),
	}
	if delta := dslStr(dslPosOrNamed(pos, 2, named, "delta")); delta != "" {
		props["delta"] = delta
	}
	if tone := dslStr(dslPosOrNamed(pos, 3, named, "tone")); tone != "" {
		props["tone"] = tone
	}
	return c.b.add("Metric", props)
}

func (c *dslCompiler) buildKeyValue(pos []any, named map[string]any) (string, error) {
	items := dslPosOrNamed(pos, 0, named, "items")
	if items == nil {
		return "", newErr("KeyValue requires items", http.StatusBadRequest)
	}
	return c.b.add("KeyValue", map[string]any{"items": items}), nil
}

func (c *dslCompiler) buildTable(pos []any, named map[string]any) (string, error) {
	cols, ok := dslPosOrNamed(pos, 0, named, "columns").([]any)
	if !ok || len(cols) == 0 {
		return "", newErr("Table requires non-empty columns", http.StatusBadRequest)
	}
	rows, _ := dslPosOrNamed(pos, 1, named, "rows").([]any)
	if rows == nil {
		rows = []any{}
	}
	props := map[string]any{"columns": cols, "rows": rows}
	if act := dslStr(named["row_action"]); act != "" {
		props["rowAction"] = map[string]any{"prompt": act}
	}
	return c.b.add("Table", props), nil
}

func (c *dslCompiler) buildTextField(name string, pos []any, named map[string]any) (string, error) {
	field := normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	if field == "" {
		return "", newErr(name+" requires a field name", http.StatusBadRequest)
	}
	variant := cmp.Or(dslStr(named["variant"]), "shortText")
	if name == "textarea" || name == "text_area" {
		variant = "longText"
	}
	setFieldDefault(c.b.dataModel, field, named["default"], "")
	props := map[string]any{
		"label":   cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value":   map[string]any{"path": "/" + field},
		"variant": variant,
	}
	if ph := dslStr(named["placeholder"]); ph != "" {
		props["placeholder"] = ph
	}
	return c.b.add("TextField", props, field), nil
}

func (c *dslCompiler) buildChoicePicker(name string, pos []any, named map[string]any) (string, error) {
	field := normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	opts, ok := dslPosOrNamed(pos, 1, named, "options").([]any)
	if field == "" || !ok || len(opts) == 0 {
		return "", newErr(name+" requires field name and non-empty options", http.StatusBadRequest)
	}
	multi := name == "multiselect" || name == "multi_select" || boolArg(named, "multiple")
	variant := "singleSelection"
	var fallback any = ""
	if multi {
		variant = "multipleSelection"
		fallback = []any{}
	}
	setFieldDefault(c.b.dataModel, field, named["default"], fallback)
	return c.b.add("ChoicePicker", map[string]any{
		"label":    cmp.Or(dslStr(dslPosOrNamed(pos, 2, named, "label")), field),
		"options":  opts,
		"value":    map[string]any{"path": "/" + field},
		"variant":  variant,
		"multiple": multi,
	}, field), nil
}

func (c *dslCompiler) buildCheckBox(pos []any, named map[string]any) (string, error) {
	field := normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	if field == "" {
		return "", newErr("CheckBox requires a field name", http.StatusBadRequest)
	}
	setFieldDefault(c.b.dataModel, field, named["default"], false)
	return c.b.add("CheckBox", map[string]any{
		"label": cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value": map[string]any{"path": "/" + field},
	}, field), nil
}

func (c *dslCompiler) buildSlider(pos []any, named map[string]any) (string, error) {
	field := normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	if field == "" {
		return "", newErr("Slider requires a field name", http.StatusBadRequest)
	}
	minVal := numOrDefault(dslPosOrNamed(pos, 1, named, "min"), 0)
	maxVal := numOrDefault(dslPosOrNamed(pos, 2, named, "max"), 100)
	stepVal := numOrDefault(named["step"], 1)
	setFieldDefault(c.b.dataModel, field, named["default"], minVal)
	return c.b.add("Slider", map[string]any{
		"label": cmp.Or(dslStr(dslPosOrNamed(pos, 3, named, "label")), field),
		"value": map[string]any{"path": "/" + field},
		"min":   minVal,
		"max":   maxVal,
		"step":  stepVal,
	}, field), nil
}

func (c *dslCompiler) buildDateInput(name string, pos []any, named map[string]any) (string, error) {
	field := normalizeFieldSlug(dslStr(dslPosOrNamed(pos, 0, named, "name", "id")))
	if field == "" {
		return "", newErr(name+" requires a field name", http.StatusBadRequest)
	}
	setFieldDefault(c.b.dataModel, field, named["default"], "")
	enableTime := strings.Contains(name, "datetime") || boolArg(named, "time") || boolArg(named, "enabletime")
	return c.b.add("DateTimeInput", map[string]any{
		"label":      cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "label")), field),
		"value":      map[string]any{"path": "/" + field},
		"enableDate": true,
		"enableTime": enableTime,
	}, field), nil
}

func (c *dslCompiler) buildButton(pos []any, named map[string]any) (string, error) {
	label := dslStr(dslPosOrNamed(pos, 0, named, "label", "text"))
	if label == "" {
		return "", newErr("Button requires a label", http.StatusBadRequest)
	}
	props := map[string]any{
		"label":   label,
		"variant": cmp.Or(dslStr(named["variant"]), "secondary"),
	}
	var fields []string
	if rawFields, ok := named["fields"].([]any); ok {
		for _, item := range rawFields {
			if s := normalizeFieldSlug(dslStr(item)); s != "" {
				fields = append(fields, s)
			}
		}
	}
	if len(fields) > 0 {
		actName := cmp.Or(dslStr(named["action"]), "submit")
		props["action"] = map[string]any{
			"event": map[string]any{
				"name":    actName,
				"context": bindFieldActionContext(fields),
			},
		}
	} else if act := dslStr(named["action"]); act != "" {
		props["action"] = map[string]any{"event": map[string]any{"name": act}}
	} else {
		props["action"] = map[string]any{"prompt": cmp.Or(dslStr(dslPosOrNamed(pos, 1, named, "prompt")), label)}
	}
	return c.b.add("Button", props), nil
}

func (c *dslCompiler) buildForm(pos []any, named map[string]any) (string, error) {
	title := dslStr(dslPosOrNamed(pos, 0, named, "title"))
	rawFields := dslPosOrNamed(pos, 1, named, "fields", "children")
	if rawFields == nil {
		return "", newErr("Form requires field components", http.StatusBadRequest)
	}
	children, err := dslChildList(rawFields)
	if err != nil {
		return "", err
	}
	collected := c.b.collectFields(children)
	actionName := cmp.Or(dslStr(named["action"]), "form_submit")
	submitLabel := cmp.Or(dslStr(named["submit"]), "Submit")
	submitID := c.b.add("Button", map[string]any{
		"label":   submitLabel,
		"variant": "primary",
		"action": map[string]any{
			"event": map[string]any{
				"name":    actionName,
				"context": bindFieldActionContext(collected),
			},
		},
	})
	btnRow := []string{submitID}
	if cancelLabel := dslStr(named["cancel"]); cancelLabel != "" {
		btnRow = append(btnRow, c.b.add("Button", map[string]any{
			"label":   cancelLabel,
			"variant": "ghost",
			"action":  map[string]any{"prompt": cancelLabel},
		}))
	}
	children = append(children, c.b.addRow(btnRow))
	return c.b.addCard(title, dslStr(named["tone"]), children), nil
}
