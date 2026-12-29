from dataclasses import replace
from unittest.mock import patch
from docreader.config import CONFIG
from docreader.parser import html_parser as p


def test_restore_retained_heading_without_restoring_navigation_or_footer():
    body = 'Applications must preserve all stated conditions when submitting a request. ' * 5
    raw = f'<nav>Global search and account menu</nav><div><h2>Conditions</h2><p>{body}</p></div><footer>Copyright and links</footer>'
    with patch.object(p, 'CONFIG', replace(CONFIG, html_main_content=True)), patch.object(p, 'extract_main_content', return_value=body.strip()):
        result = p.HTMLParser(file_name='notice.html').parse_into_text(raw.encode())
    assert '## Conditions' in result.content
    assert body.strip() in result.content
    assert 'Global search' not in result.content
    assert 'Copyright and links' not in result.content
    assert result.metadata['html_restored_section_headings'] == 1


def test_two_same_named_headings_follow_their_own_unique_body():
    a = 'The first independent operation requires written permission.'
    b = 'The second independent operation requires a completed application.'
    full = f'## Requirements\n\n{a}\n\n## Requirements\n\n{b}'
    got, count = p._restore_retained_section_headings(full, a+'\n\n'+b)
    assert got == full
    assert count == 2


def test_duplicate_or_prefix_only_paragraphs_do_not_guess_a_heading():
    body = 'This repeated opening cannot uniquely identify a source section.'
    full = f'## First actor\n\n{body}\n\n## Second actor\n\n{body}'
    assert p._restore_retained_section_headings(full, body) == (body, 0)
    common = 'This identical opening has enough text to defeat prefix matching. ' * 2
    extracted = common+'No approval is required.'
    full = '## Restricted operation\n\n'+common+'Approval is required.'
    assert p._restore_retained_section_headings(full, extracted) == (extracted, 0)


def test_literal_code_is_not_heading_alignment_evidence():
    body = 'This text is a literal example rather than an authored section.'
    full = f'```markdown\n# Literal heading\n\n{body}\n```'
    assert p._restore_retained_section_headings(full, body) == (body, 0)
    indented = f'    # Literal heading\n\n    {body}'
    assert p._restore_retained_section_headings(indented, body) == (body, 0)


def test_flattened_heading_is_restored_in_place_without_duplication():
    body = 'A retained section contains enough prose for exact alignment.'
    full = '### 适用条件\n\n'+body
    extracted = '适用条件\n\n'+body
    got, count = p._restore_retained_section_headings(full, extracted)
    assert got == full
    assert got.count('适用条件') == 1
    assert count == 1


def test_removed_sections_are_not_reintroduced():
    a = 'This retained paragraph provides the substantive rule for the reader.'
    b = 'This removed appendix is not part of the retained article body.'
    full = f'## Rule\n\n{a}\n\n## Removed appendix\n\n{b}'
    got, _ = p._restore_retained_section_headings(full, a)
    assert got == f'## Rule\n\n{a}'
    assert 'appendix' not in got
