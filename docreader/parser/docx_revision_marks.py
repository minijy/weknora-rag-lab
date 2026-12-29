"""Locate unresolved content changes in an original Word package."""

from io import BytesIO
import re
from zipfile import BadZipFile, ZipFile

from lxml import etree


_W = "{http://schemas.openxmlformats.org/wordprocessingml/2006/main}"
_PART = re.compile(r"word/(?:document|header[0-9]+|footer[0-9]+|footnotes|endnotes)\.xml")
_CHANGE_TYPES = {
    _W + "ins": "insertion",
    _W + "del": "deletion",
    _W + "moveFrom": "move_from",
    _W + "moveTo": "move_to",
}
_TEXT_TAGS = (_W + "t", _W + "delText")


def docx_revision_marks(content: bytes) -> tuple[list[dict], bool]:
    marks = []
    try:
        with ZipFile(BytesIO(content)) as archive:
            for entry in archive.infolist():
                part = entry.filename
                if not _PART.fullmatch(part):
                    continue
                root = etree.fromstring(
                    archive.read(entry),
                    parser=etree.XMLParser(resolve_entities=False, no_network=True),
                )
                body = root.find(_W + "body") if part == "word/document.xml" else None
                blocks = (
                    {element: i for i, element in enumerate(body.iterchildren(_W + "p", _W + "tbl"), 1)}
                    if body is not None else {}
                )
                for change in root.iter(*_CHANGE_TYPES):
                    if len(marks) == 64:
                        return marks, True
                    block = next((blocks[node] for node in change.iterancestors() if node in blocks), None)
                    text = "".join(node.text or "" for node in change.iter(*_TEXT_TAGS)).strip()
                    marks.append({"kind": _CHANGE_TYPES[change.tag], "part": part, "block": block, "text": text[:180]})
    except (BadZipFile, etree.XMLSyntaxError, OSError):
        # The format parser handles invalid containers and damaged parts.
        return marks, False
    return marks, False
