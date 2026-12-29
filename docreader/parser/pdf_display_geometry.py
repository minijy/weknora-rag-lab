"""Use native PDF word positions only when all recognized words match.

No PDF words are added to parser output. Offsets always select parser text.
"""
import re
import unicodedata
from collections import Counter, defaultdict, deque


def _key(word):
    return unicodedata.normalize('NFKC', word).translate(str.maketrans({'’':"'",'‘':"'",'“':'"','”':'"'}))


def align_words(text, words):
    tokens = list(re.finditer(r'\S+', text))
    if not tokens or Counter(_key(m.group()) for m in tokens) != Counter(_key(w['text']) for w in words):
        return []
    by_word = defaultdict(deque)
    for word in words:
        by_word[_key(word['text'])].append(word['bbox'])
    return [{'start':m.start(),'end':m.end(),'bbox':by_word[_key(m.group())].popleft()} for m in tokens]


def attach_display_geometry(data, source):
    import pypdfium2 as pdfium
    doc = pdfium.PdfDocument(str(source))
    try:
        by_page = defaultdict(list)
        for block in data['source_blocks']:
            if block.get('attributes',{}).get('docling_label') != 'table':
                by_page[block['locator']['page']].append(block)
        for number, blocks in by_page.items():
            page = doc[number-1]
            textpage = page.get_textpage()
            try:
                width, height = page.get_size()
                chars = []
                for i in range(textpage.count_chars()):
                    text = textpage.get_text_range(i,1)
                    box = textpage.get_charbox(i)
                    chars.append((text,[box[0]/width,1-box[3]/height,box[2]/width,1-box[1]/height]))
                for block in blocks:
                    left, top, right, bottom = block['locator']['bbox']
                    words, word, boxes = [], [], []
                    def flush():
                        if word:
                            words.append({'text':''.join(word),'bbox':[min(b[0] for b in boxes),min(b[1] for b in boxes),max(b[2] for b in boxes),max(b[3] for b in boxes)]})
                        word.clear();boxes.clear()
                    for text, box in chars:
                        inside = left-.002 <= (box[0]+box[2])/2 <= right+.002 and top-.002 <= (box[1]+box[3])/2 <= bottom+.002
                        if not inside or not text or text.isspace():
                            flush();continue
                        word.append(text);boxes.append(box)
                    flush()
                    runs = align_words(data['content'][block['start']:block['end']],words)
                    if runs:
                        block['attributes']['display_runs'] = runs
            finally:
                textpage.close();page.close()
    finally:
        doc.close()
