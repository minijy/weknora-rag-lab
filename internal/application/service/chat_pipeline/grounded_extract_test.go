package chatpipeline

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
)

type groundingModel = chat.Chat

func TestNormalizeEvidenceMatchesVisibleEscapedIdentifier(t *testing.T) {
	source := `不会执行其他隐式事务控制；任何事务控制都必须添加至 *sql\_script*。`
	quote := `不会执行其他隐式事务控制；任何事务控制都必须添加至 sql_script。`
	if normalizeEvidence(source) != normalizeEvidence(quote) {
		t.Fatal("the source and its visible excerpt should match")
	}
}

func TestNormalizeEvidenceIgnoresHanLineWrapsOnly(t *testing.T) {
	const wrapped = "协议约定的双方权利义务内容、实际履行情况等符合劳动关系\n认定标准，\r\n  人民法院应予支持。"
	const visible = "协议约定的双方权利义务内容、实际履行情况等符合劳动关系认定标准，人民法院应予支持。"
	if normalizeEvidence(wrapped) != normalizeEvidence(visible) {
		t.Fatal("a verbatim quote without PDF line wrapping should match")
	}
	for _, notVerbatim := range []string{
		strings.ReplaceAll(visible, "应予支持", "不予支持"),
		strings.ReplaceAll(visible, "，人民", "人民"),
		strings.ReplaceAll(visible, "认定标准", "认定规则"),
	} {
		if strings.Contains(normalizeEvidence(wrapped), normalizeEvidence(notVerbatim)) {
			t.Fatalf("changed source text matched: %q", notVerbatim)
		}
	}
	if normalizeEvidence("上述条款\n\n不得禁止") == normalizeEvidence("上述条款不得禁止") ||
		normalizeEvidence("service\nstarted") == normalizeEvidence("servicestarted") {
		t.Fatal("the normalizer joined a paragraph boundary or Latin words")
	}
}

func TestNormalizeEvidenceMatchesNumberedItemsAfterColon(t *testing.T) {
	const source = "经营活动应当具备下列条件：\n\n（一）实缴资本不得少于人民币二百万元；"
	const quote = "经营活动应当具备下列条件：（一）实缴资本不得少于人民币二百万元；"
	if normalizeEvidence(source) != normalizeEvidence(quote) {
		t.Fatal("rejected an exact numbered condition after a formatting break")
	}
	changed := strings.ReplaceAll(quote, "二百万元", "三百万元")
	if strings.Contains(normalizeEvidence(source), normalizeEvidence(changed)) {
		t.Fatal("accepted a changed amount")
	}
}

func TestGroundedClaimMatchesWrappedCalendarDates(t *testing.T) {
	const excerpt = "列入期限为1年（自2020年9月1日至2021年8月31日）。"
	claim := groundedClaim{
		Text:     excerpt,
		Evidence: []groundedEvidenceQuote{{Source: "chunk://2", Quote: excerpt}},
	}
	for _, source := range []string{
		"列入期限为1年（自2020\n年9月1日至2021年8月31日）。",
		"列入期限为1年（自2020年9\r\n  月1日至2021年8月31\n日）。",
	} {
		if reason := validateGroundedClaim(claim, map[string]string{"chunk://2": normalizeEvidence(source)}, nil); reason != "" {
			t.Fatalf("rejected the date with source line breaks: %s", reason)
		}
	}
	for _, source := range []string{
		"列入期限为1年（自2020\n年9月1日至2021年8月30日）。",
		"列入期限为1年（自2020\n\n年9月1日至2021年8月31日）。",
		"列入期限为1年（自2020年9月1日至2021年8月3\n1日）。",
	} {
		if reason := validateGroundedClaim(claim, map[string]string{"chunk://2": normalizeEvidence(source)}, nil); reason != "excerpt_mismatch" {
			t.Fatalf("matched a changed date, paragraph, or split number: %q (%s)", source, reason)
		}
	}
}

func TestRestoreAdjacentHanSentenceQuotes(t *testing.T) {
	const first = "乙方自签订合同并完成付费之日起有7天冷静期。"
	const second = "冷静期内解除合同不承担违约责任，已获得相同商品或服务的除外。"
	const literal = first + "\r\n \r\n" + second
	const exact = first + second
	for _, test := range []struct {
		name   string
		source string
		want   string
	}{
		{"adjacent", exact, exact},
		{"real paragraph break", first + "\n\n" + second, literal},
		{"skipped sentence", first + "部分商品须另行确认。" + second, literal},
		{"repeated match", exact + "\n\n" + exact, literal},
		{"changed fact", strings.Replace(exact, "7天", "3天", 1), literal},
	} {
		t.Run(test.name, func(t *testing.T) {
			claim := groundedClaim{Evidence: []groundedEvidenceQuote{{Source: "chunk://1", Quote: literal}}}
			restoreAdjacentHanSentenceQuotes(&claim, map[string]string{"chunk://1": normalizeEvidence(test.source)})
			if got := claim.Evidence[0].Quote; got != test.want {
				t.Fatalf("quote = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSeparatePDFSentencesRequiresAllQuotesFromSameSource(t *testing.T) {
	const amount = "本局依法决定对当事人罚款人民币四万元。"
	const term = "当事人应自收到处罚决定书之日起十五日内缴纳。"
	const source = "chunk://1"
	allowed := map[string]string{source: amount + "综上，本局同时责令改正违法行为。" + term}
	pdf := map[string]map[string]string{source: nil}
	for _, test := range []struct {
		quote string
		want  int
	}{
		{amount + term, 2},
		{term + amount, 0},
		{amount + "……" + term, 0},
		{amount + strings.Replace(term, "十五", "五十", 1), 0},
	} {
		got := separatePDFSentences(groundedEvidenceQuote{Source: source, Quote: test.quote}, pdf, allowed)
		if len(got) != test.want {
			t.Fatalf("quoted %q: got %v, want %d verified excerpts", test.quote, got, test.want)
		}
	}
}

func TestRestorePDFLayoutQuotesUsesOriginalUniqueExcerpt(t *testing.T) {
	const source = "chunk://4"
	const original = "10, SJJE, 涉及金 额, 数字, —, 必填，填写涉及 金额（单位 ：元）。"
	const copied = "10, SJJE, 涉及金额, 数字, —, 必填，填写涉及金额（单位 ：元）。"
	const marker = "@excerpt:chunk://4:1"
	allowed := map[string]string{source: normalizeEvidence(original)}
	for _, tc := range []struct {
		name, quote string
		excerpts    map[string]map[string]string
		want        string
	}{
		{"layout spaces", copied, map[string]map[string]string{source: {marker: original}}, original},
		{"punctuation spacing", strings.Replace(copied, "单位 ：", "单位：", 1), map[string]map[string]string{source: {marker: original}}, original},
		{"contiguous partial row", "填写涉及金额（单位：元）。", map[string]map[string]string{source: {marker: original}}, original},
		{"wrong unit", strings.Replace(copied, "元", "人", 1), map[string]map[string]string{source: {marker: original}}, ""},
		{"different code", strings.Replace(copied, "SJJE", "SJRS", 1), map[string]map[string]string{source: {marker: original}}, ""},
		{"split identifier", strings.Replace(copied, "SJJE", "SJ JE", 1), map[string]map[string]string{source: {marker: original}}, ""},
		{"wrong source", copied, map[string]map[string]string{"chunk://5": {"@excerpt:chunk://5:1": original}}, ""},
		{"spliced row", "涉及金额，单位：元", map[string]map[string]string{source: {marker: original}}, ""},
		{"ambiguous row", copied, map[string]map[string]string{source: {marker: original, "@excerpt:chunk://4:2": original}}, ""},
		{"ambiguous within row", "填写涉及金额（单位：元）", map[string]map[string]string{source: {marker: original + original}}, ""},
		{"ambiguous across excerpts", "填写涉及金额（单位：元）", map[string]map[string]string{source: {marker: original, "@excerpt:chunk://4:2": original + original}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim := groundedClaim{Text: "涉及金额必填，单位为元。", Evidence: []groundedEvidenceQuote{{Source: source, Quote: tc.quote}}}
			restorePDFLayoutQuotes(&claim, tc.excerpts, allowed)
			if tc.want != "" {
				if claim.Evidence[0].Quote != tc.want || validateGroundedClaim(claim, allowed, nil) != "" {
					t.Fatalf("did not restore original citation: %q", claim.Evidence[0].Quote)
				}
			} else if claim.Evidence[0].Quote != tc.quote {
				t.Fatalf("replaced an unsupported or ambiguous citation: %q", claim.Evidence[0].Quote)
			}
		})
	}
}

func TestPDFLayoutQuoteDoesNotStartOrEndWithinNumber(t *testing.T) {
	for _, tc := range [][2]string{
		{"台账至少保存13年", "3年"},
		{"金额人民币1234元", "金额人民币123"},
	} {
		if countPDFLayoutQuoteMatches(tc[0], tc[1]) != 0 {
			t.Fatalf("numeric substring matched: %q in %q", tc[1], tc[0])
		}
	}
}

func TestGroundedClaimChecksShortSpreadsheetCells(t *testing.T) {
	claim := groundedClaim{Text: "没有列出事项。"}
	if err := json.Unmarshal([]byte(`{"evidence":[{"source":"C1","quote":"A: 无"}]}`), &claim); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]string{"C1": "事项清单 A: 无"}
	sheetLines := map[string][]string{"C1": {"事项清单", "A: 无"}}
	if rejection := validateGroundedClaim(claim, allowed, sheetLines); rejection != "" {
		t.Fatal("rejected a complete spreadsheet cell")
	}
	if rejection := validateGroundedClaim(claim, allowed, nil); rejection != "short_excerpt" {
		t.Fatal("accepted a short excerpt in ordinary text")
	}
	claim.Evidence[0].Quote = "A: 有"
	if rejection := validateGroundedClaim(claim, allowed, sheetLines); rejection != "short_excerpt" {
		t.Fatal("accepted a changed cell value")
	}
}

func TestGroundedClaimChecksLabelledTransactionReferences(t *testing.T) {
	tests := []struct {
		name, claim, excerpt string
		supported            bool
	}{
		{"fabricated receipt", "银行回单号为 TEST-928384。", "行政处理决定于2020年8月7日送达。", false},
		{"exact receipt", "银行回单号：TEST-928384。", "转账凭证记载银行回单编号是TEST-928384。", true},
		{"uncited receipt", "The receipt number is TEST-928384.", "The record only describes a payment deadline.", false},
		{"longer receipt", "Receipt no. TEST-9283", "A copy lists receipt number TEST-928384.", false},
		{"wrong identifier kind", "订单号为 AB-12345。", "记录中的交易流水号为 AB-12345。", false},
		{"exact order", "Order ID is: AB-12345.", "After payment, the order number is AB-12345.", true},
		{"exact transaction", "交易编号：789012。", "汇款记录：交易流水号 789012 已登记。", true},
		{"missing information", "未提供回单号。", "公开材料只记录行政处理决定的送达。", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claim := groundedClaim{Text: tt.claim, Evidence: []groundedEvidenceQuote{{Source: "C1", Quote: tt.excerpt}}}
			allowed := map[string]string{"C1": normalizeEvidence(tt.excerpt + "\nSeparate receipt number TEST-928384.")}
			want := "unsupported_transaction_reference"
			if tt.supported {
				want = ""
			}
			if got := validateGroundedClaim(claim, allowed, nil); got != want {
				t.Fatalf("validation = %q, want %q", got, want)
			}
		})
	}
}

func TestGroundedEvidenceScopeChecksCitedSource(t *testing.T) {
	sources := map[string]string{"C1": "public_reference", "C2": "case_record", "C3": ""}
	tests := []struct {
		scope, cited, want string
	}{
		{"source", "C1", ""},
		{"requester_record", "C1", "missing_requester_record"},
		{"requester_record", "C2", ""},
		{"requester_record", "C3", "missing_requester_record"},
		{"", "C2", "invalid_evidence_scope"},
	}
	for _, tt := range tests {
		claim := groundedClaim{EvidenceScope: tt.scope, Evidence: []groundedEvidenceQuote{{Source: tt.cited}}}
		if got := validateGroundedEvidenceScope(claim, sources); got != tt.want {
			t.Errorf("scope %q, cited %q: got %q, want %q", tt.scope, tt.cited, got, tt.want)
		}
	}
}

func TestGroundedConsensusAdmitsOnlySeparatedAgreementOnPublicText(t *testing.T) {
	candidate := &types.SearchResult{ID: "legal", Content: "Statutory source text.",
		ChunkType: string(types.ChunkTypeText), HybridTopConsensus: true,
		Metadata: map[string]string{groundingScopeMetadataKey: "public_reference"}}
	res := &reranking.Result{
		Candidates: []*types.SearchResult{candidate, {ID: "other"}},
		ModelScores: []rerank.RankResult{
			{Index: 1, RelevanceScore: 0.004}, {Index: 0, RelevanceScore: 0.104},
		},
		Diagnostics: types.RerankDiagnostics{Outcome: types.RerankOutcomeAllBelowThreshold, EffectiveThreshold: 0.3},
	}
	if got, score, _ := inspectGroundedConsensus(res); got != candidate || score != 0.104 {
		t.Fatalf("expected the agreed public passage, got %v with %.3f", got, score)
	}
	res.ModelScores[0].RelevanceScore = 0.05
	if got, _, diagnostic := inspectGroundedConsensus(res); got != nil || diagnostic["lead_passed"] != false {
		t.Fatal("a close rival must keep the regular rejection")
	}
	res.ModelScores[0].RelevanceScore = 0.0001
	res.ModelScores[1].RelevanceScore = 0.081
	if got, _, diagnostic := inspectGroundedConsensus(res); got != nil ||
		diagnostic["score_passed"] != false || diagnostic["lead_passed"] != true {
		t.Fatal("a separated leader still needs to meet the minimum evidence score")
	}
	res.ModelScores[0].RelevanceScore = 0.004
	res.ModelScores[1].RelevanceScore = 0.104
	candidate.HybridTopConsensus = false
	if got, _, diagnostic := inspectGroundedConsensus(res); got != nil || diagnostic["hybrid_top_consensus"] != false {
		t.Fatal("the reranker alone cannot override rejection")
	}
	candidate.HybridTopConsensus = true
	delete(candidate.Metadata, groundingScopeMetadataKey)
	if got, _, diagnostic := inspectGroundedConsensus(res); got != nil || diagnostic["public_text"] != false {
		t.Fatal("an unclassified source cannot override rejection")
	}
}

func TestPublicGroundedEvidencePoolKeepsOnlyBoundedPublicCandidates(t *testing.T) {
	res := &reranking.Result{
		Diagnostics: types.RerankDiagnostics{TopScore: 0.203},
	}
	for i := range 6 {
		res.Candidates = append(res.Candidates, &types.SearchResult{
			ID: strconv.Itoa(i), ChunkType: string(types.ChunkTypeText),
			Metadata: map[string]string{groundingScopeMetadataKey: "public_reference"},
		})
		res.ModelScores = append(res.ModelScores, rerank.RankResult{
			Index: i, RelevanceScore: 0.203 - float64(i)*0.03,
		})
	}
	slices.Reverse(res.ModelScores)
	pool := publicGroundedEvidencePool(res)
	if len(pool) != 5 || pool[0].ID != "0" || pool[4].ID != "4" {
		t.Fatalf("unexpected evidence order: %+v", pool)
	}
	res.Diagnostics.TopScore = 0.10
	if pool := publicGroundedEvidencePool(res); len(pool) != 0 {
		t.Fatal("the public evidence pool bypassed its confidence floor")
	}
	res.Diagnostics.TopScore = 0.203
	res.Candidates[5].Metadata[groundingScopeMetadataKey] = "case_record"
	if pool := publicGroundedEvidencePool(res); len(pool) != 0 {
		t.Fatal("the public evidence pool bypassed the cutoff in a mixed collection")
	}
}

func TestPublicEvidenceReservesOnlyUniqueSameDocumentProvision(t *testing.T) {
	res := &reranking.Result{Diagnostics: types.RerankDiagnostics{TopScore: 0.8}}
	for i := range 9 {
		res.Candidates = append(res.Candidates, &types.SearchResult{
			ID: strconv.Itoa(i), KnowledgeID: "law", ChunkType: string(types.ChunkTypeText),
			Metadata: map[string]string{groundingScopeMetadataKey: "public_reference"},
		})
		res.ModelScores = append(res.ModelScores, rerank.RankResult{Index: i, RelevanceScore: 0.8 - float64(i)*0.05})
	}
	res.Candidates[0].Content = "　**第二十二条**　经营者应当履行本条例第二十一条规定的义务。"
	res.Candidates[8].Content = "　**第二十一条**　经营者应当提前公告。"
	pool := publicGroundedEvidencePool(res)
	if got := []string{pool[0].ID, pool[1].ID, pool[2].ID, pool[3].ID, pool[4].ID}; !slices.Equal(got, []string{"0", "1", "2", "3", "8"}) {
		t.Fatalf("unexpected evidence selection: %v", got)
	}
	if pool[4].Score != res.ModelScores[8].RelevanceScore {
		t.Fatal("selection changed the score")
	}
	res.Candidates[7].Content = res.Candidates[8].Content
	if pool := publicGroundedEvidencePool(res); pool[4].ID != "4" {
		t.Fatal("ambiguous provisions must leave the normal evidence selection intact")
	}
	res.Candidates[7].Content = ""
	res.Candidates[8].KnowledgeID = "other-version"
	if pool := publicGroundedEvidencePool(res); pool[4].ID != "4" {
		t.Fatal("cross-document substitution is prohibited")
	}
}

func TestGroundedPassagesKeepVersionAndJurisdictionWithTheirSource(t *testing.T) {
	old := &types.SearchResult{ID: "old", KnowledgeID: "law-original", Content: "Original text",
		Metadata: map[string]string{groundingScopeMetadataKey: "public_reference", "jurisdiction": "CN", "source_version": "2007 原始版", "grounding_document_kind": "regulation"}}
	revised := &types.SearchResult{ID: "new", KnowledgeID: "law-revised", Content: "Revised text",
		Metadata: map[string]string{groundingScopeMetadataKey: "public_reference", "jurisdiction": "CN", "source_version": "2012 修订版", "grounding_document_kind": "unknown"}}
	unmarked := &types.SearchResult{ID: "other", Content: "Unscoped text",
		Metadata: map[string]string{"jurisdiction": "GB", "source_version": "2025", "grounding_document_kind": "contract_template"}}
	rows := []*types.SearchResult{old, revised, unmarked}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState:   types.PipelineState{MergeResult: rows, RerankResult: rows},
	}
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(rows)
	passages := groundedPassages(cm, registry)
	if len(passages) != 3 || passages[0].Version != "2007 原始版" || passages[1].Version != "2012 修订版" ||
		passages[1].Jurisdiction != "CN" || passages[2].Version != "" || passages[2].Jurisdiction != "" ||
		passages[0].DocumentKind != "regulation" || passages[1].DocumentKind != "" || passages[2].DocumentKind != "" {
		t.Fatalf("incorrect source provenance: %+v", passages)
	}
}

func TestGroundedPassagesPreserveModelEvidenceBelowAnswerPrefix(t *testing.T) {
	var ranked []*types.SearchResult
	for i := range 12 {
		ranked = append(ranked, &types.SearchResult{
			ID: strconv.Itoa(i), Content: "Distinct evidence " + strconv.Itoa(i),
		})
	}
	modelPool := []*types.SearchResult{ranked[0], ranked[10], ranked[8], ranked[7], ranked[9]}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState: types.PipelineState{
			RerankResult: ranked, MergeResult: ranked,
			GroundedSupplements: publicEvidenceOutsideAnswerPrefix(ranked, modelPool),
		},
	}
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(ranked)
	passages := groundedPassages(cm, registry)
	if len(passages) != maxGroundedEvidencePassages {
		t.Fatalf("passages = %d, want %d", len(passages), maxGroundedEvidencePassages)
	}
	for _, source := range modelPool {
		if !slices.ContainsFunc(passages, func(p groundedPassage) bool { return p.ID == registry.ChunkHandle(source.ID) }) {
			t.Errorf("model-ranked evidence %s was dropped before answering", source.ID)
		}
	}
}

func TestGroundedPassagesBoundInputWithoutRemovingLeadingEvidence(t *testing.T) {
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
	}
	for i := range 12 {
		cm.RerankResult = append(cm.RerankResult, &types.SearchResult{
			ID: strconv.Itoa(i), Content: strings.Repeat("证", 900),
		})
	}
	cm.MergeResult = cm.RerankResult
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(cm.MergeResult)
	passages := groundedPassages(cm, registry)
	if len(passages) != 6 {
		t.Fatalf("passages = %d, want 6", len(passages))
	}
	total := 0
	for i, passage := range passages {
		if passage.ID != registry.ChunkHandle(cm.RerankResult[i].ID) {
			t.Fatalf("passage %d changed the rerank order", i)
		}
		total += len([]rune(passage.Text))
	}
	if total != 5000 {
		t.Fatalf("evidence length = %d, want 5000 runes", total)
	}
}

func TestGroundedPassagesRemoveDuplicateTextWithinOneDocument(t *testing.T) {
	first := &types.SearchResult{ID: "first", KnowledgeID: "one", Content: "The documented default is enabled."}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
	}
	cm.RerankResult = []*types.SearchResult{first}
	for i := range 8 {
		cm.RerankResult = append(cm.RerankResult, &types.SearchResult{
			ID: strconv.Itoa(i), KnowledgeID: "one", Content: first.Content,
		})
	}
	cm.RerankResult = append(cm.RerankResult, &types.SearchResult{
		ID: "second", KnowledgeID: "two", Content: first.Content,
	}, &types.SearchResult{
		ID: "detail", KnowledgeID: "one", Content: "The operator can disable the feature.",
	})
	cm.MergeResult = cm.RerankResult
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(cm.MergeResult)
	passages := groundedPassages(cm, registry)
	for i, id := range []string{"first", "second", "detail"} {
		if len(passages) != 3 || passages[i].ID != registry.ChunkHandle(id) {
			t.Fatalf("unexpected compacted evidence: %+v", passages)
		}
	}
}

type groundingTestModel struct {
	groundingModel
	ask func([]chat.Message, *chat.ChatOptions) *types.ChatResponse
}

func (m groundingTestModel) Chat(_ context.Context, messages []chat.Message, options *chat.ChatOptions) (*types.ChatResponse, error) {
	return m.ask(messages, options), nil
}

func TestGroundedAnswerUsesOneCallAndCitesSupplement(t *testing.T) {
	ctx := context.Background()
	primary := &types.SearchResult{ID: "primary", Content: "The input streams can be merged."}
	extra := &types.SearchResult{ID: "extra", Content: "The input streams must be sorted first."}
	ranked := &reranking.Result{
		Candidates: []*types.SearchResult{primary, extra},
		ModelScores: []rerank.RankResult{
			{Index: 0, RelevanceScore: 0.46}, {Index: 1, RelevanceScore: 0.21},
		},
		Diagnostics: types.RerankDiagnostics{Outcome: types.RerankOutcomeOK, EffectiveThreshold: 0.30},
	}
	if supplemental := groundedSupplements(ctx, "", ranked); supplemental != nil {
		t.Fatal("supplement admitted without a passing result")
	}
	ranked.Results = []*types.SearchResult{primary}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed, FallbackResponse: "Insufficient evidence."},
		PipelineState: types.PipelineState{
			RerankResult: ranked.Results, MergeResult: ranked.Results, GroundedSupplements: groundedSupplements(ctx, "", ranked),
		},
	}
	cm.Query = "What order must the input streams be in, and what is the limit?"
	_, registry := prepareMessagesWithModelContext(ctx, cm)
	handle := registry.ChunkHandle(extra.ID)
	sourceEnum, _ := json.Marshal([]string{registry.ChunkHandle(primary.ID), handle})
	calls := 0
	model := groundingTestModel{ask: func(messages []chat.Message, options *chat.ChatOptions) *types.ChatResponse {
		calls++
		if handle == "" || !strings.Contains(messages[len(messages)-1].Content, extra.Content) || len(options.Format) == 0 {
			t.Fatalf("missing supplemental evidence or schema: %+v", messages)
		}
		if !options.UseNativeJSONSchema || !json.Valid(options.Format) ||
			!strings.Contains(string(options.Format), `"source":{"type":"string","enum":`+string(sourceEnum)) {
			t.Fatalf("answer schema does not constrain sources to the exposed handles: %s", options.Format)
		}
		return &types.ChatResponse{Content: `{"claims":[{"evidence_scope":"source","question_span":"What order must the input streams be in","text":"Presort each stream.","evidence":[{"source":"` + handle + `","quote":"The input streams must be sorted first."}]}],"missing":["what is the limit?"]}`}
	}}
	answer, err := groundedExtract(ctx, model, nil, cm, registry)
	if err != nil {
		t.Fatal(err)
	}
	decoded := registry.DecodeOutputText(answer.Content)
	if calls != 1 || !strings.HasPrefix(decoded, "Presort each stream. ") ||
		!strings.Contains(decoded, `chunk_id="extra"`) ||
		!strings.Contains(decoded, `quote="The input streams must be sorted first."`) ||
		!strings.HasSuffix(decoded, "\n\nInsufficient evidence. what is the limit?") {
		t.Fatalf("answer = %q (%d calls)", decoded, calls)
	}
}

func TestGroundedAnswerOnlyNamesVerifiedMissingQuestionParts(t *testing.T) {
	const question = "How long must records be saved, and when are they issued?"
	const firstPoint = "How long must records be saved"
	const secondPoint = "when are they issued?"
	const unknownPoint = "Maximum number of employees"
	const sourceText = "Records must be saved for three years and issued on the payment date."
	const refusal = "Insufficient evidence."
	for _, tc := range []struct {
		name, scope, text, missing, want string
	}{
		{"unasked item after full coverage", question, sourceText, unknownPoint, ""},
		{"unverified missing item on partial coverage", firstPoint, "Three years.", unknownPoint, refusal},
		{"identified missing item", firstPoint, "Three years.", secondPoint, refusal + " " + secondPoint},
		{"standalone question with verified evidence", firstPoint + "?", "Three years.", secondPoint, refusal + " " + secondPoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []*types.SearchResult{{ID: "records", Content: sourceText}}
			cm := &types.ChatManage{
				PipelineRequest: types.PipelineRequest{FallbackResponse: refusal},
				PipelineState:   types.PipelineState{MergeResult: rows, RerankResult: rows},
			}
			cm.Query = question
			registry := modelcontext.NewRegistry(true)
			registry.RegisterSearchResults(rows)
			handle := registry.ChunkHandle("records")
			model := groundingTestModel{ask: func(_ []chat.Message, _ *chat.ChatOptions) *types.ChatResponse {
				body, err := json.Marshal(map[string]any{
					"claims":  []groundedClaim{{EvidenceScope: "source", QuestionSpan: tc.scope, Text: tc.text, Evidence: []groundedEvidenceQuote{{Source: handle, Quote: sourceText}}}},
					"missing": []string{tc.missing},
				})
				if err != nil {
					t.Fatal(err)
				}
				return &types.ChatResponse{Content: string(body)}
			}}
			answer, err := groundedExtract(context.Background(), model, nil, cm, registry)
			if err != nil {
				t.Fatal(err)
			}
			rendered := registry.DecodeOutputText(answer.Content)
			if !strings.HasPrefix(rendered, tc.text) || strings.Contains(rendered, unknownPoint) ||
				(tc.want == "" && strings.Contains(rendered, refusal)) ||
				(tc.want != "" && !strings.HasSuffix(rendered, "\n\n"+tc.want)) {
				t.Fatalf("answer = %q, expected verified missing line %q", rendered, tc.want)
			}
		})
	}
}

func TestGroundedSupplementsKeepOnlyExplicitlyNamedAlternateSource(t *testing.T) {
	primary := &types.SearchResult{ID: "a", KnowledgeID: "one", Content: "Main evidence."}
	unrelated := &types.SearchResult{ID: "b", KnowledgeID: "two", KnowledgeTitle: "Other Guide", Content: "Unrelated evidence."}
	snapshot := &types.SearchResult{ID: "c", KnowledgeID: "three", KnowledgeTitle: "Snapshot Reads.html", Content: "Read snapshots stay unchanged."}
	detail := &types.SearchResult{ID: "d", KnowledgeID: "three", KnowledgeTitle: "Snapshot Reads.html", Content: "This holds for the duration of the transaction."}
	result := &reranking.Result{
		Candidates: []*types.SearchResult{primary, unrelated, snapshot, detail},
		Results:    []*types.SearchResult{primary, {ID: "e", KnowledgeID: "one"}},
		ModelScores: []rerank.RankResult{
			{Index: 0, RelevanceScore: 0.6}, {Index: 1, RelevanceScore: 0.25},
			{Index: 2, RelevanceScore: 0.2}, {Index: 3, RelevanceScore: 0.09},
		},
		Diagnostics: types.RerankDiagnostics{Outcome: types.RerankOutcomeOK, EffectiveThreshold: 0.3},
	}
	ctx := context.Background()
	if evidence := groundedSupplements(ctx, "How do Snapshot Reads work?", result); len(evidence) != 2 ||
		evidence[0] != snapshot || evidence[1] != detail {
		t.Fatalf("unexpected alternate source evidence: %v", evidence)
	}
	if evidence := groundedSupplements(ctx, "How do reads work?", result); len(evidence) != 0 {
		t.Fatalf("accepted a source whose full title was absent: %v", evidence)
	}
	result.Results = nil
	if evidence := groundedSupplements(ctx, "How do Snapshot Reads work?", result); len(evidence) != 0 {
		t.Fatalf("bypassed the empty results guard: %v", evidence)
	}
}

func TestGroundedComparisonSupplementsAllowDifferentEvidenceFromPassingSources(t *testing.T) {
	first := &types.SearchResult{ID: "a", KnowledgeID: "one", KnowledgeTitle: "Atlas Reference.md", Content: "An adjacent topic."}
	second := &types.SearchResult{ID: "b", KnowledgeID: "one", KnowledgeTitle: first.KnowledgeTitle, Content: "Another adjacent topic."}
	other := &types.SearchResult{ID: "c", KnowledgeID: "two", KnowledgeTitle: "Beacon Guide.md", Content: "An overview of BeaconSuite."}
	detail := &types.SearchResult{ID: "d", KnowledgeID: "one", KnowledgeTitle: first.KnowledgeTitle, Content: "Direct evidence."}
	secondDetail := &types.SearchResult{ID: "e", KnowledgeID: "two", KnowledgeTitle: other.KnowledgeTitle, Content: "Independent direct evidence."}
	unrelated := &types.SearchResult{ID: "f", KnowledgeID: "three", KnowledgeTitle: "Extra.md", Content: "Outside the passing sources."}
	result := &reranking.Result{
		Candidates: []*types.SearchResult{first, second, other, detail, secondDetail, unrelated},
		Results:    []*types.SearchResult{first, second, other},
		ModelScores: []rerank.RankResult{
			{Index: 0, RelevanceScore: 0.7}, {Index: 1, RelevanceScore: 0.6},
			{Index: 2, RelevanceScore: 0.4}, {Index: 5, RelevanceScore: 0.29},
			{Index: 3, RelevanceScore: 0.27}, {Index: 4, RelevanceScore: 0.21},
		},
		Diagnostics: types.RerankDiagnostics{Outcome: types.RerankOutcomeOK, EffectiveThreshold: 0.3},
	}
	ctx := context.Background()
	if evidence := groundedSupplements(ctx, "Compare Atlas and Beacon", result); len(evidence) != 2 ||
		evidence[0] != detail || evidence[1] != secondDetail {
		t.Fatalf("unexpected comparison evidence: %v", evidence)
	}
	if evidence := groundedSupplements(ctx, "Compare Atlas and BeaconSuite", result); len(evidence) != 2 {
		t.Fatalf("documented long name did not identify the source: %v", evidence)
	}
	if evidence := groundedSupplements(ctx, "Compare Atlas and BeaconUnknown", result); len(evidence) != 0 {
		t.Fatalf("matched a prefix without a documented long name: %v", evidence)
	}
	if evidence := groundedSupplements(ctx, "How does Atlas work?", result); len(evidence) != 0 {
		t.Fatalf("opened comparison evidence for one named source: %v", evidence)
	}
	result.ModelScores[5].RelevanceScore = 0.19
	if evidence := groundedSupplements(ctx, "Compare Atlas and Beacon", result); len(evidence) != 1 || evidence[0] != detail {
		t.Fatalf("accepted evidence below the comparison floor: %v", evidence)
	}
}

func TestGroundedAnswerRejectsUnexposedAndInventedQuotes(t *testing.T) {
	first := &types.SearchResult{ID: "first", Content: "The pond is 12 feet deep."}
	second := &types.SearchResult{ID: "second", Content: "The bridge carries a water pipe."}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed, FallbackResponse: "Insufficient evidence."},
		PipelineState: types.PipelineState{
			MergeResult:  []*types.SearchResult{first, second},
			RerankResult: []*types.SearchResult{first, second},
		},
	}
	cm.Query = "How deep is the pond? How tall is the bridge? How old is the bridge?"
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(GroundedAnswerReferences(cm))
	firstHandle := registry.ChunkHandle(first.ID)
	secondHandle := registry.ChunkHandle(second.ID)
	model := groundingTestModel{ask: func(messages []chat.Message, _ *chat.ChatOptions) *types.ChatResponse {
		return &types.ChatResponse{Content: `{"claims":[
			{"evidence_scope":"source","question_span":"How deep is the pond?","text":"It is 12 feet deep.","evidence":[{"source":"` + firstHandle + `","quote":"The pond is 12 feet deep."}]},
			{"evidence_scope":"source","question_span":"How deep is the pond","text":"The pond is shallow.","evidence":[{"source":"` + firstHandle + `","quote":"The pond is 12 feet deep."}]},
			{"evidence_scope":"source","question_span":"How tall is the bridge?","text":"The bridge is 14 feet tall.","evidence":[{"source":"` + secondHandle + `","quote":"The bridge is 14 feet tall."}]},
			{"evidence_scope":"source","question_span":"How old is the bridge?","text":"The bridge is tall.","evidence":[{"source":"chunk://999","quote":"The bridge carries a water pipe."}]}
		],"missing":[]}`}
	}}
	answer, err := groundedExtract(context.Background(), model, nil, cm, registry)
	if err != nil {
		t.Fatal(err)
	}
	decoded := registry.DecodeOutputText(answer.Content)
	if !strings.HasPrefix(decoded, "It is 12 feet deep. ") ||
		!strings.Contains(decoded, `chunk_id="`+first.ID+`"`) ||
		strings.Count(decoded, "<kb ") != 1 || !strings.HasSuffix(decoded, "\n\nInsufficient evidence.") {
		t.Fatalf("answer = %q", decoded)
	}

	cm.RerankResult = nil
	model.ask = func([]chat.Message, *chat.ChatOptions) *types.ChatResponse {
		t.Fatal("model called without evidence")
		return nil
	}
	answer, err = groundedExtract(context.Background(), model, nil, cm, registry)
	if err != nil || answer.Content != "Insufficient evidence." {
		t.Fatalf("empty evidence = %+v, err = %v", answer, err)
	}

	cm.RerankResult = []*types.SearchResult{first}
	for _, result := range []*types.ChatResponse{
		nil,
		{FinishReason: "length", Content: `{"claims":[`},
		{FinishReason: "stop", Content: "invalid JSON"},
	} {
		calls := 0
		model.ask = func([]chat.Message, *chat.ChatOptions) *types.ChatResponse {
			calls++
			return result
		}
		if answer, err := groundedExtract(context.Background(), model, nil, cm, registry); answer != nil || err == nil {
			t.Fatalf("invalid model output should fail as a model error, got answer=%+v, err=%v", answer, err)
		}
		expected := 1
		if result != nil && result.FinishReason == "length" {
			expected = 2
		}
		if calls != expected {
			t.Fatalf("model calls = %d, want %d", calls, expected)
		}
	}
}

func TestGroundedAnswerRecoversOutputLimitOnceWithIdenticalEvidence(t *testing.T) {
	chunk := &types.SearchResult{ID: "first", Content: "The pond is 12 feet deep."}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState: types.PipelineState{
			MergeResult: []*types.SearchResult{chunk}, RerankResult: []*types.SearchResult{chunk},
		},
	}
	cm.Query = "How deep is the pond?"
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(cm.MergeResult)
	for _, finish := range []string{"length", types.FinishReasonIncomplete, "stop"} {
		t.Run(finish, func(t *testing.T) {
			calls := 0
			var evidence string
			model := groundingTestModel{ask: func(messages []chat.Message, opt *chat.ChatOptions) *types.ChatResponse {
				calls++
				if calls == 1 {
					evidence = messages[1].Content
					return &types.ChatResponse{FinishReason: finish, Content: `{"claims":[`, Usage: types.TokenUsage{TotalTokens: 100}}
				}
				if calls != 2 || messages[1].Content != evidence || opt.CompletionBudget() != 512 ||
					opt.ReasoningEffort != api.ReasoningMinimal {
					t.Fatalf("retry %d changed its evidence or budget", calls)
				}
				return &types.ChatResponse{FinishReason: "stop", Usage: types.TokenUsage{TotalTokens: 80},
					Content: `{"claims":[{"evidence_scope":"source","question_span":"How deep is the pond?","text":"12 feet deep.","evidence":[{"source":"` +
						registry.ChunkHandle(chunk.ID) + `","quote":"The pond is 12 feet deep."}]}],"missing":[]}`}
			}}
			answer, err := groundedExtract(context.Background(), model,
				&chat.ChatOptions{MaxCompletionTokens: 512, ReasoningEffort: api.ReasoningLow}, cm, registry)
			if finish == "length" {
				if err != nil || calls != 2 || answer.Usage.TotalTokens != 180 || !strings.Contains(answer.Content, "12 feet deep.") {
					t.Fatalf("recovery failed: answer=%+v calls=%d err=%v", answer, calls, err)
				}
			} else if err == nil || calls != 1 {
				t.Fatalf("unexpected retry: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestGroundedAnswerKeepsTwoSourcedSidesOfTheSameComparison(t *testing.T) {
	first := &types.SearchResult{ID: "first", Content: "The north gate opens at dawn."}
	second := &types.SearchResult{ID: "second", Content: "The south gate opens at noon."}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState: types.PipelineState{
			MergeResult:  []*types.SearchResult{first, second},
			RerankResult: []*types.SearchResult{first, second},
		},
	}
	cm.Query = "Compare the opening times of the north and south gates."
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(cm.MergeResult)
	model := groundingTestModel{ask: func([]chat.Message, *chat.ChatOptions) *types.ChatResponse {
		return &types.ChatResponse{Content: `{"claims":[
			{"evidence_scope":"source","question_span":"` + cm.Query + `","text":"The north gate opens at dawn.","evidence":[{"source":"` +
			registry.ChunkHandle(first.ID) + `","quote":"The north gate opens at dawn."}]},
			{"evidence_scope":"source","question_span":"` + cm.Query + `","text":"The south gate opens at noon.","evidence":[{"source":"` +
			registry.ChunkHandle(second.ID) + `","quote":"The south gate opens at noon."}]}
		],"missing":[]}`}
	}}
	answer, err := groundedExtract(context.Background(), model, nil, cm, registry)
	if err != nil || strings.Count(answer.Content, "<ref ") != 2 {
		t.Fatalf("comparison lost one side: answer=%+v err=%v", answer, err)
	}
}

func TestGroundedSheetCellIDsResolveToVisibleSource(t *testing.T) {
	source := "A: 13,E: Long note\nSecond line,F: 一般检查事项,G: 现场检查,H: 区级劳动保障监察机构"
	cells := groundedSheetCells("chunk://5", source, true)
	id := "@cell:chunk://5:3"
	if got := cells[id]; got != "F: 一般检查事项" {
		t.Fatalf("incorrect reconstructed cell: %q", got)
	}
	if _, ok := cells["@cell:chunk://5:5"]; ok {
		t.Fatal("a truncated trailing cell received a citation ID")
	}
	var claim groundedClaim
	if err := json.Unmarshal([]byte(`{"text":"一般检查事项。","evidence":[{"source":"chunk://5","quote":"@cell:chunk://5:3"}]}`), &claim); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]string{"chunk://5": normalizeEvidence(source), "chunk://6": normalizeEvidence(source)}
	catalog := map[string]map[string]string{"chunk://5": cells, "chunk://6": groundedSheetCells("chunk://6", source, true)}
	sheetLines := make(map[string][]string)
	claim.Evidence[0].Source = "chunk://6"
	if got := resolveGroundedCells(&claim, catalog, allowed, sheetLines); got != "unknown_sheet_cell" {
		t.Fatalf("cross-source cell check got %q", got)
	}
	claim.Evidence[0].Source = "chunk://5"
	if got := resolveGroundedCells(&claim, catalog, allowed, sheetLines); got != "" {
		t.Fatalf("valid cell check got %q", got)
	}
	if got := validateGroundedClaim(claim, allowed, sheetLines); got != "" || claim.Evidence[0].Quote != cells[id] {
		t.Fatalf("citation validation got %q and %+v", got, claim.Evidence[0])
	}
}

func TestGroundedShortSheetLiteralRequiresCompleteCell(t *testing.T) {
	const source = "D: 从轻情形,E: 一般,F: 责令限期改正，可以处4.4万元至7.6万元罚款。"
	allowed := map[string]string{"chunk://4": normalizeEvidence(source), "chunk://5": normalizeEvidence(source)}
	for _, tc := range []struct{ id, quote, want string }{
		{"chunk://4", "E: 一般", ""},
		{"chunk://4", "D: 从轻", "short_excerpt"},
		{"chunk://4", "E: 从重", "short_excerpt"},
		{"chunk://5", "E: 一般", "short_excerpt"},
		{"chunk://4", "F: 责令限期改正，可以处4.4万元至8.6万元罚款。", "excerpt_mismatch"},
	} {
		claim := groundedClaim{Text: "一般档可以罚款。", Evidence: []groundedEvidenceQuote{{Source: tc.id, Quote: tc.quote}}}
		lines := make(map[string][]string)
		catalog := map[string]map[string]string{"chunk://4": groundedSheetCells("chunk://4", source, false)}
		if got := resolveGroundedCells(&claim, catalog, allowed, lines); got != "" {
			t.Fatalf("resolve %q: %s", tc.quote, got)
		}
		if got := validateGroundedClaim(claim, allowed, lines); got != tc.want {
			t.Fatalf("validate %s %q = %q, want %q", tc.id, tc.quote, got, tc.want)
		}
	}
}

func TestGroundedOCRJoinsVerifiedAcrossPageContinuation(t *testing.T) {
	left := "可在期限内提起诉讼。逾"
	right := "期不提出申请的，将依法处理。"
	text := left + "\n\n![record_page_1.jpg](resource://page-one)\n\n" + right
	locators := types.SourceLocators{
		{Type: types.SourceLocatorPDF, Page: 1, Quote: left, Mapping: "exact", SourceHash: "original", BBox: []float64{0.1, 0.8, 0.8, 0.9}},
		{Type: types.SourceLocatorPDF, Page: 2, Quote: right, Mapping: "exact", SourceHash: "original", BBox: []float64{0.1, 0.2, 0.8, 0.3}},
	}
	if got := normalizeEvidence(groundedOCRContinuations(text, locators)); got != left+right {
		t.Fatalf("exact page continuation did not rejoin: %q", got)
	}
	locators[1].Page = 3
	if got := groundedOCRContinuations(text, locators); got != text {
		t.Fatal("non-consecutive page evidence was merged")
	}
}

func TestResolveGroundedProseExcerpts(t *testing.T) {
	const source = "chunk://5"
	const first = "期限届满且未提出书面异议的，双方可以另行协商后续安排。"
	const second = "本款仅适用于书面通知已经送达的情形。"
	const passage = first + second + "尚未完整返回的第三段证据"
	marked, excerpts := markGroundedExcerpts(source, passage, nil)
	if len(excerpts) != 2 || excerpts["@excerpt:chunk://5:1"] != first || excerpts["@excerpt:chunk://5:2"] != second ||
		!strings.Contains(marked, "[@excerpt:chunk://5:2]"+second+"[/excerpt]") || !strings.HasSuffix(marked, "尚未完整返回的第三段证据") {
		t.Fatalf("unexpected evidence markers: %q (%v)", marked, excerpts)
	}
	_, other := markGroundedExcerpts("chunk://6", passage, nil)
	catalog := map[string]map[string]string{source: excerpts, "chunk://6": other}
	var claim groundedClaim
	if err := json.Unmarshal([]byte(`{"text":"双方可以协商后续安排。","evidence":[{"source":"chunk://6","quote":"@excerpt:chunk://5:1"}]}`), &claim); err != nil {
		t.Fatal(err)
	}
	if got := resolveGroundedExcerpts(&claim, catalog); got != "unknown_excerpt" {
		t.Fatalf("cross-source excerpt accepted: %q", got)
	}
	claim.Evidence[0].Source = source
	if got := resolveGroundedExcerpts(&claim, catalog); got != "" {
		t.Fatalf("valid excerpt rejected: %q", got)
	}
	if claim.Evidence[0].Quote != first {
		t.Fatalf("resolved excerpt: %q", claim.Evidence[0].Quote)
	}
	claim.Evidence[0].Quote = "chunk://5:2"
	if got := resolveGroundedExcerpts(&claim, catalog); got != "" || claim.Evidence[0].Quote != second {
		t.Fatalf("source-bound excerpt without marker prefix: %q (%s)", claim.Evidence[0].Quote, got)
	}
	claim.Evidence[0].Quote = "[@excerpt:chunk://5:1]"
	if got := resolveGroundedExcerpts(&claim, catalog); got != "" || claim.Evidence[0].Quote != first {
		t.Fatalf("source-bound excerpt with brackets: %q (%s)", claim.Evidence[0].Quote, got)
	}
	claim.Evidence[0].Quote = "[@excerpt:chunk://6:1]" + first + "[/excerpt]"
	if got := resolveGroundedExcerpts(&claim, catalog); got != "unknown_excerpt" {
		t.Fatalf("foreign embedded tag accepted: %q", got)
	}
	claim.Evidence[0].Quote = "@excerpt:chunk://5:1]" + first + "[/excerpt][@excerpt:chunk://5:2]" + second + "[/excerpt]"
	if got := resolveGroundedExcerpts(&claim, catalog); got != "" || claim.Evidence[0].Quote != first+second {
		t.Fatalf("literal quote with a known tag: %q (%s)", claim.Evidence[0].Quote, got)
	}
	if got := validateGroundedClaim(claim, map[string]string{source: normalizeEvidence(passage)}, nil); got != "" {
		t.Fatalf("original passage did not validate: %q", got)
	}
}

func TestUncoveredQuestionWordsIgnoreOnlyCoordinatingConjunctions(t *testing.T) {
	question := "When is payment due, and what happens when it is late?"
	second := strings.Index(question, "what happens")
	firstEnd := strings.Index(question, ",")
	if hasUncoveredQuestionWords(question, func(i int) bool { return i < firstEnd || i >= second }) {
		t.Fatal("a covered question should not be marked missing because of its conjunction")
	}
	if !hasUncoveredQuestionWords(question, func(i int) bool { return i < firstEnd }) {
		t.Fatal("the unanswered second point was ignored")
	}
}

func TestGroundedClaimQuestionRangeAcceptsStandalonePunctuation(t *testing.T) {
	question := groundedQuestionScope("Under the guide, when do wages fall due, and when are they not payable?")
	start, end := groundedClaimQuestionRange(question, "When do wages fall due?")
	if start < 0 || question[start:end] != "when do wages fall due" {
		t.Fatalf("unexpected span: %d..%d", start, end)
	}
	for _, invalid := range []string{"When are they payable?", "Hen do wages fall due?", "When do wages become due?"} {
		if start, _ := groundedClaimQuestionRange(question, invalid); start >= 0 {
			t.Errorf("matched altered wording %q", invalid)
		}
	}
}

func TestGroundedQuestionScopeKeepsNegation(t *testing.T) {
	question := groundedQuestionScope("How many weeks of pay did that item represent?")
	if !strings.Contains(question, groundedQuestionScope("How many weeks of pay that item represent")) {
		t.Fatal(question)
	}
	if got := groundedQuestionScope("Why did the tribunal not award notice pay?"); got != "Why the tribunal not award notice pay?" {
		t.Fatal(got)
	}
}

func TestResolveGroundedTypedExcerptReferences(t *testing.T) {
	const source = "chunk://1"
	const id = "@excerpt:chunk://1:1"
	const text = "An employer must keep an accurate and complete record of each payment."
	catalog := map[string]map[string]string{source: {id: text}}
	for _, tc := range []struct {
		name     string
		evidence groundedEvidenceQuote
		want     string
	}{
		{"canonical identifier resolves its own source", groundedEvidenceQuote{ExcerptID: id}, ""},
		{"missing source with unknown identifier", groundedEvidenceQuote{ExcerptID: "@excerpt:chunk://2:1"}, "unknown_excerpt"},
		{"missing source with abbreviated identifier", groundedEvidenceQuote{ExcerptID: "chunk://1:1"}, "unknown_excerpt"},
		{"owned excerpt", groundedEvidenceQuote{Source: source, ExcerptID: id}, ""},
		{"owned excerpt without marker prefix", groundedEvidenceQuote{Source: source, ExcerptID: "chunk://1:1"}, ""},
		{"mixed types", groundedEvidenceQuote{Source: source, ExcerptID: id, Quote: text}, "ambiguous_excerpt"},
		{"wrong source", groundedEvidenceQuote{Source: "chunk://2", ExcerptID: id}, "unknown_excerpt"},
		{"wrong source without marker prefix", groundedEvidenceQuote{Source: "chunk://2", ExcerptID: "chunk://1:1"}, "unknown_excerpt"},
		{"unknown excerpt", groundedEvidenceQuote{Source: source, ExcerptID: "@excerpt:chunk://1:2"}, "unknown_excerpt"},
		{"prose in id", groundedEvidenceQuote{Source: source, ExcerptID: id + " " + text}, "unknown_excerpt"},
		{"joined ids", groundedEvidenceQuote{Source: source, ExcerptID: id + id}, "unknown_excerpt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim := groundedClaim{Text: text, Evidence: []groundedEvidenceQuote{tc.evidence}}
			if got := resolveGroundedExcerpts(&claim, catalog); got != tc.want {
				t.Fatalf("excerpt resolution = %q, want %q", got, tc.want)
			}
			if tc.want == "" && (claim.Evidence[0].Quote != text ||
				validateGroundedClaim(claim, map[string]string{source: normalizeEvidence(text)}, nil) != "") {
				t.Fatalf("resolved excerpt does not validate against original source: %+v", claim.Evidence[0])
			}
		})
	}
}

func TestRestoreVerbatimNumericCitations(t *testing.T) {
	const area = "The minimum usable area is 3.4 square metres per person."
	const bedLimit = "There may be no more than 6 beds in a bedroom."
	const source = "chunk://1"
	const other = "chunk://2"
	catalog := map[string]map[string]string{
		source: {"@excerpt:chunk://1:1": area, "@excerpt:chunk://1:2": bedLimit},
		other:  {"@excerpt:chunk://2:1": area},
	}
	sources := map[string]string{source: normalizeEvidence(area + "\n" + bedLimit), other: normalizeEvidence(area)}
	for _, tc := range []struct {
		name, claim, cited string
		restore            bool
	}{
		{"exact separate passage", area + "\n" + bedLimit, source, true},
		{"changed decimal", strings.Replace(area, "3.4", "4.3", 1) + "\n" + bedLimit, source, false},
		{"embedded negation", "It is false that " + area + "\n" + bedLimit, source, false},
		{"only another chunk cited", area + "\n" + bedLimit, "chunk://3", false},
		{"ambiguous duplicate", area + " " + area + "\n" + bedLimit, source, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim := groundedClaim{Text: tc.claim, Evidence: []groundedEvidenceQuote{{Source: tc.cited, Quote: bedLimit}}}
			restoreVerbatimNumericCitations(&claim, catalog, sources)
			if !tc.restore {
				if len(claim.Evidence) != 1 {
					t.Fatalf("unexpected restored evidence: %+v", claim.Evidence)
				}
				return
			}
			if len(claim.Evidence) != 2 || claim.Evidence[1] != (groundedEvidenceQuote{Source: source, Quote: area}) {
				t.Fatalf("expected original same-chunk quote: %+v", claim.Evidence)
			}
		})
	}
}

func TestGroundedPDFExcerptKeepsWrappedConditions(t *testing.T) {
	const start = "逾期未申请复议，也未起诉且未履行处罚"
	const end = "决定的，行政机关将申请人民法院强制执行。"
	const paragraph = start + "\n" + end
	const text = "行政救济事项\n\n" + paragraph
	_, excerpts := markGroundedExcerpts("chunk://1", text, types.SourceLocators{{Type: types.SourceLocatorPDF}})
	if len(excerpts) != 1 || excerpts["@excerpt:chunk://1:1"] != paragraph {
		t.Fatalf("wrapped PDF condition was separated: %v", excerpts)
	}
}

func TestGroundedPDFEnglishExcerptPreservesSentenceAndAmounts(t *testing.T) {
	const deadline = "The payment is due in 2.5 days."
	const approval = "Dr. Grey must give\nprior written approval for any other payment arrangement."
	const incomplete = " There may be"
	text := deadline + " " + approval + incomplete
	marked, excerpts := markGroundedExcerpts("chunk://1", text, types.SourceLocators{
		{Type: types.SourceLocatorPDF, Mapping: "exact", SourceHash: "original", Page: 1},
	})
	if len(excerpts) != 2 || excerpts["@excerpt:chunk://1:1"] != deadline || excerpts["@excerpt:chunk://1:2"] != approval {
		t.Fatalf("English PDF sentence was not preserved: %v", excerpts)
	}
	plain := strings.ReplaceAll(groundedExcerptTag.ReplaceAllString(marked, ""), "[/excerpt]", "")
	if plain != text {
		t.Fatalf("annotation changed the text: %q", plain)
	}
}

func TestGroundedPDFExcerptUsesVerbatimLocatorText(t *testing.T) {
	const area = "(1) At least 3.4 square metres of floor area must be available per person."
	const beds = "(3) There shall be no more than six beds in one bedroom."
	const repeated = "Application form template for approved employers"
	const other = "The employer shall sign the final form."
	text := area + "\n" + repeated + "\n" + other + "\n" + beds + "\n" + repeated
	locator := func(quote string) types.SourceLocator {
		return types.SourceLocator{Type: types.SourceLocatorPDF, Mapping: "exact", Page: 4, SourceHash: "original", Quote: quote}
	}
	approximate := locator(other)
	approximate.Mapping = "approximate"
	marked, excerpts := markGroundedExcerpts("chunk://1", text, types.SourceLocators{
		locator(beds), locator(area), locator(area), approximate, locator(repeated), locator(strings.Replace(area, "3.4", "4.3", 1)),
	})
	if len(excerpts) != 2 || excerpts["@excerpt:chunk://1:1"] != area || excerpts["@excerpt:chunk://1:2"] != beds {
		t.Fatalf("did not select unique, exact PDF locator text in source order: %v", excerpts)
	}
	plain := strings.ReplaceAll(groundedExcerptTag.ReplaceAllString(marked, ""), "[/excerpt]", "")
	if plain != text {
		t.Fatalf("marking changed the source: %q", plain)
	}
}

func TestGroundedAnswerRendersTypedPDFExcerpts(t *testing.T) {
	const question = "What floor area is required, and what is the bed limit?"
	const area = "There must be 3.4 square metres per person."
	const beds = "There shall be no more than six beds in one bedroom."
	result := &types.SearchResult{
		ID: "accommodation", Content: area + "\n" + beds,
		SourceLocators: types.SourceLocators{
			{Type: types.SourceLocatorPDF, Page: 4, Mapping: "exact", SourceHash: "original", Quote: area},
			{Type: types.SourceLocatorPDF, Page: 4, Mapping: "exact", SourceHash: "original", Quote: beds},
		},
	}
	rows := []*types.SearchResult{result}
	cm := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: rows, RerankResult: rows}}
	cm.Query = question
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(rows)
	handle := registry.ChunkHandle(result.ID)
	calls := 0
	model := groundingTestModel{ask: func(messages []chat.Message, options *chat.ChatOptions) *types.ChatResponse {
		calls++
		idEnum, _ := json.Marshal([]string{"@e1", "@e2"})
		if !strings.Contains(string(options.Format), `"required":["excerpt_id"]`) ||
			strings.Contains(string(options.Format), `"required":["source","excerpt_id"]`) ||
			!strings.Contains(string(options.Format), `"excerpt_id":{"type":"string","enum":`+string(idEnum)) ||
			!strings.Contains(messages[len(messages)-1].Content, "[@e2]"+beds) {
			t.Fatal("the PDF locator excerpt was not exposed as structured evidence")
		}
		encoded, err := json.Marshal(struct {
			Claims  []groundedClaim `json:"claims"`
			Missing []string        `json:"missing"`
		}{
			Claims: []groundedClaim{{EvidenceScope: "source", QuestionSpan: question, Text: "[@e1]3.4 square metres per person and six beds.[/excerpt]\n" + handle + ":2",
				Evidence: []groundedEvidenceQuote{
					{ExcerptID: "@e1"},
					{ExcerptID: "@e2"},
				}}},
			Missing: []string{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return &types.ChatResponse{Content: string(encoded)}
	}}
	answer, err := groundedExtract(context.Background(), model, nil, cm, registry)
	if err != nil {
		t.Fatal(err)
	}
	rendered := registry.DecodeOutputText(answer.Content)
	if calls != 1 || strings.Count(rendered, `chunk_id="accommodation"`) != 2 ||
		!strings.HasPrefix(rendered, "3.4 square metres per person and six beds.") ||
		strings.Contains(rendered, "@excerpt:") || strings.Contains(rendered, "@e1") || strings.Contains(rendered, "[/excerpt]") ||
		!strings.Contains(rendered, `quote="`+area+`"`) ||
		!strings.Contains(rendered, `quote="`+beds+`"`) {
		t.Fatalf("expected one generation and two original PDF citations, got %d calls and %q", calls, rendered)
	}
}

func TestGroundedCompactExcerptsKeepSourceAndAvoidLiteralCollisions(t *testing.T) {
	const first = "chunk://1"
	const second = "chunk://2"
	originals := []groundedPassage{{ID: first, Text: "这是一段可唯一定位的中文来源原文。"}, {ID: second, Text: "这是另外一处可以定位的独立证据文本。"}}
	prompt := slices.Clone(originals)
	excerpts := make(map[string]map[string]string)
	for i, p := range prompt {
		id := "@excerpt:" + p.ID + ":1"
		prompt[i].Text = "[" + id + "]" + p.Text + "[/excerpt]"
		excerpts[p.ID] = map[string]string{id: p.Text}
	}
	marked := slices.Clone(prompt)
	aliases := compactGroundedExcerptIDs(prompt, originals, excerpts)
	if len(aliases) != 2 || aliases["@e1"] == aliases["@e2"] {
		t.Fatalf("expected distinct excerpt IDs: %v", aliases)
	}
	for i, p := range prompt {
		if got := expandGroundedExcerptIDs(p.Text, aliases); got != marked[i].Text {
			t.Fatalf("evidence round trip changed %q to %q", marked[i].Text, got)
		}
	}
	claim := groundedClaim{Evidence: []groundedEvidenceQuote{{Source: second, ExcerptID: expandGroundedExcerptIDs("@e1", aliases)}}}
	if got := resolveGroundedExcerpts(&claim, excerpts); got != "unknown_excerpt" {
		t.Fatalf("cross-source alias was not rejected: %q", got)
	}
	originals[0].Text += " literal @e1"
	if got := compactGroundedExcerptIDs(marked, originals, excerpts); got != nil {
		t.Fatalf("source containing literal short ID must keep the original markers: %v", got)
	}
}

func TestGroundedAnswerKeepsDistinctEvidenceInOnePassage(t *testing.T) {
	const question = "How much notice do workers with 7 and 13 years receive?"
	const shortService = "Workers get one week for each year between 2 and 12 years."
	const longService = "Workers get 12 weeks if employed for 12 years or more."
	result := &types.SearchResult{ID: "notice", Content: shortService + "\n" + longService}
	rows := []*types.SearchResult{result}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState:   types.PipelineState{MergeResult: rows, RerankResult: rows},
	}
	cm.Query = question
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(rows)
	handle := registry.ChunkHandle(result.ID)
	model := groundingTestModel{ask: func(_ []chat.Message, _ *chat.ChatOptions) *types.ChatResponse {
		return &types.ChatResponse{Content: `{"claims":[
			{"evidence_scope":"source","question_span":"` + question + `","text":"The first worker gets 7 weeks.","evidence":[{"source":"` + handle + `","quote":"` + shortService + `"}]},
			{"evidence_scope":"source","question_span":"` + question + `","text":"The second worker gets 12 weeks.","evidence":[{"source":"` + handle + `","quote":"` + longService + `"}]}
		],"missing":[]}`}
	}}
	answer, err := groundedExtract(context.Background(), model, nil, cm, registry)
	if err != nil || strings.Count(answer.Content, "<ref ") != 2 {
		t.Fatalf("lost one requested fact: answer=%+v err=%v", answer, err)
	}
}

func TestGroundedWorksheetPassagesRetainDistinctRowScope(t *testing.T) {
	first := &types.SearchResult{ID: "first", KnowledgeID: "sheet", Content: "K: 10000元",
		ContextHeader:  "Source line 17 | Record: B: 5 | 裁量阶次: 一般",
		Metadata:       map[string]string{groundingScopeMetadataKey: "public_reference"},
		SourceLocators: types.SourceLocators{{Type: types.SourceLocatorSheet, Sheet: "行政裁量", RowStart: 12}},
	}
	second := *first
	second.ID = "second"
	second.ContextHeader = "Source line 18 | Record: B: 6 | 裁量阶次: 一般"
	second.SourceLocators = types.SourceLocators{{Type: types.SourceLocatorSheet, Sheet: "行政裁量", RowStart: 13}}
	rows := []*types.SearchResult{first, &second}
	cm := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
		PipelineState:   types.PipelineState{MergeResult: rows, RerankResult: rows},
	}
	registry := modelcontext.NewRegistry(true)
	registry.RegisterSearchResults(rows)
	passages := groundedPassages(cm, registry)
	if len(passages) != 2 || passages[0].Text != first.Content || passages[1].RowContext != second.ContextHeader {
		t.Fatalf("different worksheet rows were merged or their evidence was rewritten: %+v", passages)
	}
}

func TestRestoreShortJSONFieldQuotesRequiresExactValueInTheCitedField(t *testing.T) {
	sources := map[string]string{
		"date":     "\"comments_close_on\": \"2024-01-08\"\n}",
		"type":     "\"type\": \"Rule\",",
		"repeated": "\"start\": \"2024-01-08\",\n\"end\": \"2024-01-08\"",
		"nested":   "\"date\": [\"2024-01-08\"]",
		"missing":  "\"effective_on\": null,",
	}
	for _, tc := range []struct{ source, quote, want string }{
		{"date", "2024-01-08", `"comments_close_on": "2024-01-08"`},
		{"type", "Rule", `"type": "Rule"`},
		{"date", "2024-01", "2024-01"},
		{"date", "2025-05-12", "2025-05-12"},
		{"repeated", "2024-01-08", "2024-01-08"},
		{"nested", "2024-01-08", "2024-01-08"},
		{"missing", "null", "null"},
		{"unknown", "Rule", "Rule"},
	} {
		t.Run(tc.source+"/"+tc.quote, func(t *testing.T) {
			claim := groundedClaim{Evidence: []groundedEvidenceQuote{{Source: tc.source, Quote: tc.quote}}}
			restoreShortJSONFieldQuotes(&claim, sources)
			if got := claim.Evidence[0].Quote; got != tc.want {
				t.Fatalf("got quote %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGroundedPDFExcerptRestoresSentenceFromBrokenWordLocators(t *testing.T) {
	const rule = "For purposes of this section, a State\n" +
		"statute, regulation, order, or interpretation is not inconsistent with the provisions of this part if the protection\n" +
		"such statute, regulation, order, or interpretation affords any consumer is\n" +
		"greater than the protection provided\nunder this part."
	const title = "(b) Greater protection under State law."
	const next = "§ 464.5 Severability."
	text := title + "\n" + rule + "\n\n" + next
	locator := func(quote string) types.SourceLocator {
		return types.SourceLocator{Type: types.SourceLocatorPDF, Mapping: "exact", Page: 2, SourceHash: "original", Quote: quote}
	}
	marked, excerpts := markGroundedExcerpts("chunk://1", text, types.SourceLocators{
		locator("tation is not inconsistent with the provisions of this part if the protection"),
		locator("such statute, regulation, order, or in"),
		locator(next),
	})
	if len(excerpts) != 2 || excerpts["@excerpt:chunk://1:1"] != rule || excerpts["@excerpt:chunk://1:2"] != next {
		t.Fatalf("did not retain the full condition and next section separately: %v", excerpts)
	}
	plain := strings.ReplaceAll(groundedExcerptTag.ReplaceAllString(marked, ""), "[/excerpt]", "")
	if plain != text {
		t.Fatalf("annotation changed the source: %q", plain)
	}
	_, excerpts = markGroundedExcerpts("chunk://1", strings.TrimSuffix(rule, "under this part."), types.SourceLocators{
		locator("tation is not inconsistent with the provisions of this part if the protection"),
	})
	if len(excerpts) != 0 {
		t.Fatalf("marked an incomplete sentence from a broken-word locator: %v", excerpts)
	}
}

func TestGroundedAnswerRequestsExactJSONFieldValuesOnlyForStructuredSource(t *testing.T) {
	const question = "What is the record's status?"
	for _, tc := range []struct {
		filename, header string
		structured       bool
	}{
		{filename: "record.json", header: "JSON path: /status", structured: true},
		{filename: "record.json", header: "Appendix"},
		{filename: "note.txt", header: "JSON path: /status"},
	} {
		t.Run(tc.filename+"/"+tc.header, func(t *testing.T) {
			source := &types.SearchResult{ID: "record", KnowledgeFilename: tc.filename,
				ContextHeader: tc.header, Content: `"status": "Under review",`}
			cm := &types.ChatManage{
				PipelineRequest: types.PipelineRequest{FallbackStrategy: types.FallbackStrategyFixed},
				PipelineState:   types.PipelineState{RerankResult: []*types.SearchResult{source}, MergeResult: []*types.SearchResult{source}},
			}
			cm.Query = question
			ctx := context.Background()
			_, registry := prepareMessagesWithModelContext(ctx, cm)
			handle := registry.ChunkHandle(source.ID)
			calls := 0
			model := groundingTestModel{ask: func(messages []chat.Message, _ *chat.ChatOptions) *types.ChatResponse {
				calls++
				if got := strings.Contains(messages[0].Content, "For a requested JSON field"); got != tc.structured {
					t.Fatalf("structured-source instruction = %t, want %t", got, tc.structured)
				}
				if !strings.Contains(messages[1].Content, `Under review`) {
					t.Fatalf("the original field was not exposed in the evidence: %q", messages[1].Content)
				}
				return &types.ChatResponse{Content: `{"claims":[{"evidence_scope":"source","question_span":"` + question +
					`","text":"The status is Under review.","evidence":[{"source":"` + handle +
					`","quote":"\"status\": \"Under review\""}]}],"missing":[]}`}
			}}
			answer, err := groundedExtract(ctx, model, nil, cm, registry)
			if err != nil || calls != 1 || !strings.Contains(answer.Content, "Under review") {
				t.Fatalf("answer = %+v, calls = %d, err = %v", answer, calls, err)
			}
		})
	}
}
