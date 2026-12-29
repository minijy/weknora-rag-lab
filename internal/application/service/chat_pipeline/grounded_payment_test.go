package chatpipeline

import "testing"

func TestGroundedPaymentDateRequiresEvidenceOfTheSameEvent(t *testing.T) {
	for _, tc := range []struct {
		name, claim string
		quotes      []string
		want        string
	}{
		{"service date", "该公司于2020年8月7日向工人汇款。",
			[]string{"该行政处理决定于2020年8月7日送达，责令在十五日内支付工资。"}, "unsupported_payment_date"},
		{"actual disbursement", "该公司于2020年8月7日向工人汇款。",
			[]string{"转账记录显示该公司于2020年8月7日向职工汇款。"}, ""},
		{"notice and completed payment on a different day", "该公司于2020年8月7日向工人汇款。",
			[]string{"该行政处理决定于2020年8月7日送达。公司于2020年8月16日向工人汇款。"}, "unsupported_payment_date"},
		{"scheduled transfer", "该公司于2020年8月7日向工人汇款。",
			[]string{"该公司计划于2020年8月7日向工人汇款。"}, "unsupported_payment_date"},
		{"explicit nonpayment", "该公司于2020年8月7日向工人汇款。",
			[]string{"该公司没有于2020年8月7日向工人汇款。"}, "unsupported_payment_date"},
		{"date-only evidence from one source and transfer from another", "The employer paid on May 12, 2025.",
			[]string{"The order was served on May 12, 2025.", "The record shows that the employer paid the wages."}, "unsupported_payment_date"},
		{"actual payment with equivalent date format", "The employer paid on May 12, 2025.",
			[]string{"The bank recorded the payment date: 2025-05-12."}, ""},
		{"conditional payment", "The employer paid on May 12, 2025.",
			[]string{"If the employer paid on May 12, 2025, no interest would be due."}, "unsupported_payment_date"},
		{"unrelated legal date", "The final rule is effective on May 12, 2025.",
			[]string{"The final rule is effective on May 12, 2025."}, ""},
		{"actual deadline, not a completion claim", "The employer must pay the wages on May 12, 2025.",
			[]string{"The employer must pay the wages on May 12, 2025."}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed := make(map[string]string)
			claim := groundedClaim{Text: tc.claim}
			for _, quote := range tc.quotes {
				allowed[quote] = normalizeEvidence(quote)
				claim.Evidence = append(claim.Evidence, groundedEvidenceQuote{Source: quote, Quote: quote})
			}
			if got := validateGroundedClaim(claim, allowed, nil); got != tc.want {
				t.Fatalf("validation = %q, want %q", got, tc.want)
			}
		})
	}
}
