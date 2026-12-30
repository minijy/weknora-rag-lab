import test from 'node:test'
import assert from 'node:assert/strict'
import { pdfReviewDisplayText } from './pdfReviewText'
test('only removes generated ATX heading markers for display, including wrapped headings',()=>{
 const text='### 2023 No. 140\n### HIGHWAYS, ENGLAND'
 assert.equal(pdfReviewDisplayText(text,'heading'),'2023 No. 140\nHIGHWAYS, ENGLAND')
 assert.equal(text,'### 2023 No. 140\n### HIGHWAYS, ENGLAND')
 assert.equal(pdfReviewDisplayText(text,'text'),text)
 assert.equal(pdfReviewDisplayText('###123 and C#','heading'),'###123 and C#')
})
import { recoverPdfReviewGeometry } from './pdfReviewText'
const norm = (s:string)=>s.toLowerCase().replace(/\s+/g,'')
test('recovers only uniquely matching recognized lines without borrowing wording',()=>{
 const lines=[{text:'A complete title',bbox:[.1,.2,.9,.25]},{text:'continues here',bbox:[.2,.26,.8,.3]}]
 const result=recoverPdfReviewGeometry('### A complete title\n### continues here','heading',lines,norm)!
 assert.deepEqual(result.bbox,[.1,.2,.9,.3])
 assert.equal(result.displayRuns.length,2)
 assert.equal(recoverPdfReviewGeometry('### Wrong title','heading',lines,norm),undefined)
 assert.equal(recoverPdfReviewGeometry('A complete title','heading',[lines[0]!,lines[0]!],norm),undefined)
 assert.equal(recoverPdfReviewGeometry('A complete title','image',lines,norm),undefined)
})
