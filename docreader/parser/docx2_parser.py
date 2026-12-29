import logging
from io import BytesIO

from docx import Document as WordDocument
from docx.opc.constants import RELATIONSHIP_TYPE as RT
from docx.oxml.ns import qn
from lxml import etree

from docreader.models.document import Document
from docreader.parser.chain_parser import FirstParser
from docreader.parser.docx_parser import DocxParser
from docreader.parser.markitdown_parser import MarkitdownParser

logger = logging.getLogger(__name__)


class Docx2Parser(FirstParser):
    _parser_cls = (MarkitdownParser, DocxParser)

    def parse_into_text(self, content: bytes) -> Document:
        document = super().parse_into_text(content)
        if not document.content:
            return document
        try:
            word = WordDocument(BytesIO(content))
            sections = {
                RT.HEADER: ("Headers", []),
                RT.FOOTER: ("Footers", []),
                RT.FOOTNOTES: ("Footnotes", []),
                RT.ENDNOTES: ("Endnotes", []),
            }
            recorded = set()
            for rel in word.part.rels.values():
                if rel.is_external or rel.reltype not in sections:
                    continue
                _, lines = sections[rel.reltype]
                part = etree.fromstring(rel.target_part.blob, parser=etree.XMLParser(resolve_entities=False))
                for paragraph in part.iter(qn("w:p")):
                    value = _static_paragraph_text(paragraph)
                    if value and value not in recorded:
                        recorded.add(value)
                        lines.append(value)
            for heading, lines in sections.values():
                if lines:
                    document.content = "\n\n".join((document.content, f"## {heading}", *lines))
        except Exception:
            logger.debug("Unable to read DOCX header, footer or note parts", exc_info=True)
        return document


def _static_paragraph_text(paragraph: etree._Element) -> str:
    paragraph_tag, text_tag, field_tag, simple_field = map(qn, ("w:p", "w:t", "w:fldChar", "w:fldSimple"))
    pieces = []
    depth = 0
    for node in paragraph.iter(field_tag, text_tag):
        if next(node.iterancestors(paragraph_tag)) is not paragraph:
            continue
        if node.tag == field_tag:
            kind = node.get(qn("w:fldCharType"))
            if kind == "begin":
                depth += 1
            elif kind == "end":
                depth = max(0, depth - 1)
        elif depth == 0 and next(node.iterancestors(simple_field), None) is None:
            pieces.append(node.text or "")
    return "".join(pieces).strip()


if __name__ == "__main__":
    logging.basicConfig(level=logging.DEBUG)

    your_file = "/path/to/your/file.docx"
    parser = Docx2Parser(separators=[".", "?", "!", "。", "？", "！"])
    with open(your_file, "rb") as f:
        content = f.read()

        document = parser.parse(content)
        for cc in document.chunks:
            logger.info(f"chunk: {cc}")

        # document = parser.parse_into_text(content)
        # logger.info(f"docx content: {document.content}")
        # logger.info(f"find images {document.images.keys()}")
