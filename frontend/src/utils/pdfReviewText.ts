/** Display parser-generated heading markup without changing stored text offsets. */
export function pdfReviewDisplayText(text: string, kind?: string): string {
  return kind === 'heading' ? text.replace(/^ {0,3}#{1,6}[ \t]+/gm, '') : text
}

export type ReviewLine = { text: string; bbox: number[] }
// Only recover uniquely verified native lines; never add native wording.
export function recoverPdfReviewGeometry(text: string, kind: string | undefined, native: ReviewLine[], normalize: (s: string) => string) {
  if (!['text', 'heading', 'legal_clause'].includes(kind || '')) return undefined
  const runs: {start: number; end: number; bbox: number[]}[] = []
  let start = 0
  for (const line of text.split('\n')) {
    const visible = pdfReviewDisplayText(line, kind).trim()
    if (visible) {
      const key = normalize(visible)
      if (Array.from(key).length < 2) return undefined
      const matches = native.filter(row => normalize(row.text) === key)
      if (matches.length !== 1) return undefined
      runs.push({start, end: start + Array.from(line).length, bbox: matches[0]!.bbox})
    }
    start += Array.from(line).length + 1
  }
  if (!runs.length) return undefined
  return { bbox: [Math.min(...runs.map(r=>r.bbox[0]!)), Math.min(...runs.map(r=>r.bbox[1]!)), Math.max(...runs.map(r=>r.bbox[2]!)), Math.max(...runs.map(r=>r.bbox[3]!))], displayRuns: runs }
}
