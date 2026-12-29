package chatpipeline

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// Only extract explicit links from a completed payment to its date. A date
// anywhere in the same citation does not establish when a payment happened.
const groundedPaymentDate = `([0-9]{4}年[0-9]{1,2}月[0-9]{1,2}日|[0-9]{4}-[0-9]{2}-[0-9]{2}|(?i:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|Jun(?:e)?|Jul(?:y)?|Aug(?:ust)?|Sep(?:tember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?) [0-9]{1,2},? [0-9]{4})`
const groundedEnglishPayment = `(?:paid|(?:remitted|transferred|credited|received|settled) (?:the |a )?(?:wages|funds|payment|balance|fees|debt|money))`
const groundedChinesePayment = `(?:汇款|付款|支付|转账|发放|到账|结清)`

var groundedPaymentDatePattern = regexp.MustCompile(groundedPaymentDate)
var groundedPaymentClauses = regexp.MustCompile(`[。；！？;!?]+|[.]\s+`)
var groundedUnconfirmedPayment = regexp.MustCompile(`(?i)尚未|没有|并未|未(?:能|曾|于|在|付款|汇款|转账|支付|发放|到账|结清)|未履行|(?:应当|应于|必须|拟于|计划|责令|限令|要求|须于|据称|如果|若于)|\b(?:if|not|never|unpaid|must|shall|should|will|would|may|due|required|ordered|scheduled|planned|expected|alleged)\b|\bto be paid\b`)

var groundedPaymentPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?:于|在) *` + groundedPaymentDate + ` *(?:已(?:经)?|实际|成功)? *(?:通过银行|以银行转账方式)? *(?:向[^，。；！？]{1,18}?)?` + groundedChinesePayment),
	regexp.MustCompile(`(?:实际)?` + groundedChinesePayment + `(?:日期|时间)(?:为|是|[：:])? *` + groundedPaymentDate),
	regexp.MustCompile(`(?i)\b` + groundedEnglishPayment + `(?: [^,.!?;]{1,55}?)? on ` + groundedPaymentDate + `\b`),
	regexp.MustCompile(`(?i)\b(?:payment|remittance|transfer|settlement) date(?: was| is|:)? ` + groundedPaymentDate + `\b`),
}

func groundedPaymentDates(text string) []string {
	var dates []string
	for _, clause := range groundedPaymentClauses.Split(normalizeEvidence(text), -1) {
		// A month name inside a date is not a modal, e.g. May.
		if groundedUnconfirmedPayment.MatchString(groundedPaymentDatePattern.ReplaceAllString(clause, " ")) {
			continue
		}
		for _, pattern := range groundedPaymentPatterns {
			for _, match := range pattern.FindAllStringSubmatch(clause, -1) {
				date := strings.ReplaceAll(match[1], ",", "")
				for _, layout := range []string{"2006年1月2日", time.DateOnly, "January 2 2006", "Jan 2 2006"} {
					if parsed, err := time.Parse(layout, date); err == nil {
						dates = append(dates, parsed.Format(time.DateOnly))
						break
					}
				}
			}
		}
	}
	return dates
}

func groundedPaymentDatesSupported(claim groundedClaim) bool {
	for _, date := range groundedPaymentDates(claim.Text) {
		if !slices.ContainsFunc(claim.Evidence, func(proof groundedEvidenceQuote) bool {
			return slices.Contains(groundedPaymentDates(proof.Quote), date)
		}) {
			return false
		}
	}
	return true
}
