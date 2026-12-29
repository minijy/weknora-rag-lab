from docreader.parser.markdown_parser import MarkdownParser, _visible_markdown_projection


def test_closed_comment_block_removes_only_hidden_prose_and_retains_lines():
    original = '正文甲\n<!-- draft\nnot a rule\n-->\n正文乙\n'
    visible, spans = _visible_markdown_projection(original)
    assert visible == '正文甲\n\n\n\n正文乙\n'
    assert original[spans[0]['start']:spans[0]['end']] == '<!-- draft\nnot a rule\n-->'
    assert original.splitlines().index('正文乙') == visible.splitlines().index('正文乙')


def test_apparent_fences_inside_comment_do_not_capture_visible_body():
    source = '<!--\n```md\nnot visible\n```\n-->\n# 正文\n不得修改数据。\n'
    got, _ = _visible_markdown_projection(source)
    assert '# 正文\n不得修改数据。' in got
    assert 'not visible' not in got


def test_literal_fenced_inline_and_indented_comments_are_preserved():
    cases = [
        '```html\n<!-- literal -->\n```\n',
        '````md\n```html\n<!-- literal -->\n```\n````\n',
        '~~~html\n<!-- literal -->\n~~~\n',
        '> ```html\n> <!-- literal -->\n> ```\n',
        '    <!-- literal -->\n',
        '`<!-- literal -->`\n',
        'Text <!-- inline not projected by this conservative filter --> tail\n',
    ]
    for source in cases:
        got, spans = _visible_markdown_projection(source)
        assert got == source
        assert spans == []


def test_unclosed_comment_and_unclosed_fence_never_delete_the_rest():
    for source in ['<!-- uncertain\n正文不能丢。', '```html\n<!-- literal -->\n正文']:
        got, spans = _visible_markdown_projection(source)
        assert got == source
        assert not spans


def test_closing_fence_needs_matching_kind_and_length():
    source = '````html\n```\n<!-- literal -->\n````\n<!-- hidden -->\n正文'
    got, spans = _visible_markdown_projection(source)
    assert '<!-- literal -->' in got
    assert 'hidden' not in got
    assert len(spans) == 1


def test_visible_tail_and_crlf_are_preserved():
    source = '<!-- hidden\r\nmore -->正文\r\n末尾'
    got, _ = _visible_markdown_projection(source)
    assert got == '\r\n正文\r\n末尾'


def test_hidden_images_do_not_enter_image_extraction():
    source = '<!-- ![](data:image/png;base64,aGVsbG8=) -->\n正文'
    doc = MarkdownParser(file_name='example.md').parse_into_text(source.encode())
    assert not doc.images
    assert 'base64' not in doc.content
    assert doc.metadata['markdown_hidden_comment_blocks'] == 1
    assert '正文' in doc.content


def test_converted_office_page_markers_are_not_changed():
    source = '<!-- Slide number: 1 -->\n正文'
    doc = MarkdownParser(file_name='slides.pptx', file_type='pptx').parse_into_text(source.encode())
    assert doc.content == source
    assert 'markdown_hidden_comment_blocks' not in doc.metadata
