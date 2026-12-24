package extraction

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
)

// fakeConverse answers each section call from a per-section script.
type fakeConverse struct {
	mu      sync.Mutex
	answer  func(group []string) (*bedrockruntime.ConverseOutput, error)
	schemas []map[string]any
	inputs  []*bedrockruntime.ConverseInput
}

func (f *fakeConverse) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	spec := in.ToolConfig.Tools[0].(*types.ToolMemberToolSpec).Value
	b, _ := spec.InputSchema.(*types.ToolInputSchemaMemberJson).Value.MarshalSmithyDocument()
	var schema map[string]any
	_ = json.Unmarshal(b, &schema)
	var group []string
	for _, k := range schema["required"].([]any) {
		group = append(group, k.(string))
	}
	f.mu.Lock()
	f.schemas = append(f.schemas, schema)
	f.inputs = append(f.inputs, in)
	f.mu.Unlock()
	return f.answer(group)
}

func toolCall(stop types.StopReason, input map[string]any) *bedrockruntime.ConverseOutput {
	return &bedrockruntime.ConverseOutput{
		StopReason: stop,
		Usage:      &types.TokenUsage{InputTokens: aws.Int32(100), OutputTokens: aws.Int32(10)},
		Output: &types.ConverseOutputMemberMessage{Value: types.Message{Role: types.ConversationRoleAssistant, Content: []types.ContentBlock{
			&types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{Name: aws.String(toolName), ToolUseId: aws.String("t1"), Input: document.NewLazyDocument(input)}},
		}}},
	}
}

// fromDraft answers each group with that part of a valid draft, written the
// way the tool schema asks: "" and 0 instead of null.
func fromDraft(t *testing.T, d Draft) func([]string) (*bedrockruntime.ConverseOutput, error) {
	b, _ := json.Marshal(d)
	s := strings.NewReplacer(`"text":null`, `"text":""`, `"evidence":null`, `"evidence":""`, `"page":null`, `"page":0`).Replace(string(b))
	var full map[string]any
	if err := json.Unmarshal([]byte(s), &full); err != nil {
		t.Fatal(err)
	}
	return func(group []string) (*bedrockruntime.ConverseOutput, error) {
		part := map[string]any{}
		for _, k := range group {
			part[k] = full[k]
		}
		return toolCall(types.StopReasonToolUse, part), nil
	}
}

func sampleDraft() Draft {
	d := Skeleton()
	d.Document.Kind = "invoice"
	v := func(s string) Value {
		return Value{Text: &s, Presence: "explicit", Page: new(int), Evidence: &s, Confidence: "high"}
	}
	d.Header["invoice_total"] = v("$10.00")
	*d.Header["invoice_total"].Page = 1
	d.Lines = []map[string]Value{{}}
	for _, f := range LineFields {
		d.Lines[0][f] = Missing()
	}
	d.Lines[0]["description"] = v("Peg")
	*d.Lines[0]["description"].Page = 1
	d.Notes = []string{"ok"}
	return d
}

// TestBedrock_SectionsMergeIntoAStrictDraft: one forced tool call per section
// group, results merged, "" and 0 mapped back to null, tokens summed, and the
// merged draft passes the strict Decode.
func TestBedrock_SectionsMergeIntoAStrictDraft(t *testing.T) {
	fake := &fakeConverse{answer: fromDraft(t, sampleDraft())}
	out, err := (&Bedrock{client: fake, ModelID: "m"}).Extract(context.Background(), Input{Bytes: []byte("%PDF-"), MediaType: "application/pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.schemas) != len(sectionGroups) || out.InputTokens != 100*len(sectionGroups) || out.Platform != "bedrock-converse" {
		t.Errorf("calls=%d tokens=%d platform=%s", len(fake.schemas), out.InputTokens, out.Platform)
	}
	d, err := Decode(out.Raw)
	if err != nil {
		t.Fatalf("merged draft fails Decode: %v\n%s", err, out.Raw)
	}
	if d.Header["revision"].Text != nil || d.Header["revision"].Page != nil || d.Header["invoice_total"].String() != "$10.00" {
		t.Errorf("null mapping: %+v %+v", d.Header["revision"], d.Header["invoice_total"])
	}
}

// TestBedrock_RequestShapePerModel: Claude gets auto tool choice, no
// temperature and a 64K cap (it rejects the first two, and needs the third
// for a long invoice); other models keep the forced call, temperature 0 and
// 32K. Both still produce a strict draft from the same answers.
func TestBedrock_RequestShapePerModel(t *testing.T) {
	cases := []struct {
		model       string
		forced      bool
		maxTokens   int32
		temperature bool
	}{
		{"us.anthropic.claude-sonnet-5-6", false, 64000, false},
		{"us.amazon.nova-2-lite-v1:0", true, 32000, true},
	}
	for _, c := range cases {
		fake := &fakeConverse{answer: fromDraft(t, sampleDraft())}
		out, err := (&Bedrock{client: fake, ModelID: c.model}).Extract(context.Background(), Input{Bytes: []byte("%PDF-"), MediaType: "application/pdf"})
		if err != nil {
			t.Fatalf("%s: %v", c.model, err)
		}
		if _, err := Decode(out.Raw); err != nil {
			t.Fatalf("%s: %v", c.model, err)
		}
		for _, in := range fake.inputs {
			_, forced := in.ToolConfig.ToolChoice.(*types.ToolChoiceMemberTool)
			_, auto := in.ToolConfig.ToolChoice.(*types.ToolChoiceMemberAuto)
			if forced != c.forced || auto == c.forced {
				t.Errorf("%s: tool choice %T", c.model, in.ToolConfig.ToolChoice)
			}
			if got := aws.ToInt32(in.InferenceConfig.MaxTokens); got != c.maxTokens {
				t.Errorf("%s: max tokens %d", c.model, got)
			}
			if (in.InferenceConfig.Temperature != nil) != c.temperature {
				t.Errorf("%s: temperature set = %v", c.model, in.InferenceConfig.Temperature != nil)
			}
		}
	}
}

// TestToolSchema_FitsBedrockGrammar: the tool schema has no $ref and no
// union types (Bedrock's grammar limits), each group is a strict subset, and
// the groups cover every top-level section exactly once.
func TestToolSchema_FitsBedrockGrammar(t *testing.T) {
	b, _ := json.Marshal(toolSchema())
	for _, banned := range []string{`"$ref"`, `"$defs"`, `"null"`} {
		if strings.Contains(string(b), banned) {
			t.Errorf("tool schema contains %s", banned)
		}
	}
	seen := map[string]int{}
	for _, g := range sectionGroups {
		for _, k := range g {
			seen[k]++
		}
	}
	for _, k := range Schema()["required"].([]any) {
		if seen[k.(string)] != 1 {
			t.Errorf("section %s is requested %d times", k, seen[k.(string)])
		}
	}
}

// TestBedrock_FailuresClassified: stop reasons and API errors map to
// retryable or not; one failing section fails the draft with its own code.
func TestBedrock_FailuresClassified(t *testing.T) {
	ok := fromDraft(t, sampleDraft())
	apiErr := func(code string) error { return &smithy.GenericAPIError{Code: code, Message: "x"} }
	for name, c := range map[string]struct {
		answer    func([]string) (*bedrockruntime.ConverseOutput, error)
		code      string
		retryable bool
	}{
		"malformed tool use": {func(g []string) (*bedrockruntime.ConverseOutput, error) {
			if g[0] == "header" {
				return toolCall(types.StopReasonMalformedToolUse, nil), nil
			}
			return ok(g)
		}, "stop_malformed_tool_use", true},
		"max tokens": {func([]string) (*bedrockruntime.ConverseOutput, error) {
			return toolCall(types.StopReasonMaxTokens, nil), nil
		}, "max_tokens", false},
		"filtered": {func([]string) (*bedrockruntime.ConverseOutput, error) {
			return toolCall(types.StopReasonContentFiltered, nil), nil
		}, "refused", false},
		"throttled":   {func([]string) (*bedrockruntime.ConverseOutput, error) { return nil, apiErr("ThrottlingException") }, "rate_limited", true},
		"no access":   {func([]string) (*bedrockruntime.ConverseOutput, error) { return nil, apiErr("AccessDeniedException") }, "not_authorized", true},
		"bad request": {func([]string) (*bedrockruntime.ConverseOutput, error) { return nil, apiErr("ValidationException") }, "rejected_ValidationException", false},
		"missing section": {func(g []string) (*bedrockruntime.ConverseOutput, error) {
			return toolCall(types.StopReasonToolUse, map[string]any{}), nil
		}, "schema_invalid", true},
	} {
		_, err := (&Bedrock{client: &fakeConverse{answer: c.answer}, ModelID: "m"}).Extract(context.Background(), Input{Bytes: []byte("%PDF-"), MediaType: "application/pdf"})
		var f *Failure
		if !errors.As(err, &f) || f.Code != c.code || f.Retryable != c.retryable {
			t.Errorf("%s: got %v, want %s retryable=%v", name, err, c.code, c.retryable)
		}
	}
}
