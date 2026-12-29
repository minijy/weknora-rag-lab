"""
Excel Parser Module

This module provides functionality to parse Excel files (.xlsx, .xls) into
structured Document objects with text content and chunks. It supports multiple
sheets and handles various Excel formats using pandas.
"""
import logging
import re
from io import BytesIO
from typing import Any, List

import pandas as pd

from docreader.models.document import Chunk, Document
from docreader.models.parse_manifest import (
    DocumentParseManifest,
    ParseBlock,
    ParseQualityReport,
    rebuild_parse_report,
)
from docreader.parser.base_parser import BaseParser
from docreader.parser.excel_convert import (
    convert_excel_to_xlsx_bytes,
    detect_excel_format,
    engine_for_format,
    normalize_excel_bytes,
)
from docreader.parser.xlsx_merge import fill_merged_cells_xlsx
from docreader.parser.xlsx_repair import (
    repair_xlsx_bytes,
    sanitize_xlsx_styles,
    strip_unreadable_ranges_xlsx,
)

logger = logging.getLogger(__name__)

# Pattern to detect Excel image function strings that should be excluded from
# parsed text content.  WPS uses =DISPIMG("ID",mode) to embed images in cells;
# when opened by other tools the formula may appear as plain text prefixed with
# "_xlfn." or "=".  Office 365 uses =_xlfn.IMAGE(url, ...) similarly.
# The _xlfn. prefix is optional — WPS may omit it (e.g. =DISPIMG("ID",1)).
_IMAGE_FUNC_RE = re.compile(
    r"^=?(_xlfn\.)?(DISPIMG|IMAGE)\(", re.IGNORECASE
)


def _is_image_function(value: object) -> bool:
    """Return True if *value* looks like an embedded-image function string."""
    if not isinstance(value, str):
        return False
    return _IMAGE_FUNC_RE.match(value) is not None


class ExcelParser(BaseParser):
    """Parser for Excel files (.xlsx, .xls).
    
    This parser extracts text content from Excel files by processing all sheets
    and converting each row into a structured text format. Each row becomes a
    separate chunk with key-value pairs.
    
    Features:
        - Supports multiple sheets in a single Excel file
        - Automatically removes completely empty rows
        - Converts each row to "column: value" format
        - Creates individual chunks for each row for better granularity
        
    Example:
        >>> parser = ExcelParser()
        >>> with open("data.xlsx", "rb") as f:
        ...     content = f.read()
        ...     document = parser.parse_into_text(content)
        >>> print(document.content)
        Name: John,Age: 30,City: NYC
        Name: Jane,Age: 25,City: LA
    """

    def __init__(
        self,
        file_name: str = "",
        file_type: str | None = None,
        xlsx_first_row_as_header: Any = False,
        xlsx_percent_as_text: Any = None,
        **kwargs: Any,
    ):
        super().__init__(file_name=file_name, file_type=file_type, **kwargs)
        self.xlsx_first_row_as_header = _parse_bool(xlsx_first_row_as_header)
        # Tri-state: None (or an empty value) keeps the deployment default from
        # DOCREADER_XLSX_PERCENT_AS_TEXT, an explicit value wins. Same
        # precedence as the pdf_force_scanned parser override.
        self.xlsx_percent_as_text = _parse_optional_bool(xlsx_percent_as_text)

    def parse_into_text(self, content: bytes) -> Document:
        """Parse Excel file bytes into a Document object.
        
        Args:
            content: Raw bytes of the Excel file
            
        Returns:
            Document: Parsed document containing:
                - content: Full text with all rows from all sheets
                - chunks: List of Chunk objects, one per row
                
        Note:
            - Empty rows (all NaN values) are automatically skipped
            - Each row is formatted as: "col1: val1,col2: val2,..."
            - Chunks maintain sequential ordering across all sheets
        """
        chunks: List[Chunk] = []
        text: List[str] = []
        source_blocks: List[dict] = []
        start, end = 0, 0
        merged_duplicates, workbook_formulas = _xlsx_structure(content)

        with _open_excel_file(
            content,
            file_type=self.file_type,
            percent_as_text=self.xlsx_percent_as_text,
        ) as excel_file:
            # Process each sheet in the Excel file
            for excel_sheet_name in excel_file.sheet_names:
                df = _read_sheet_dataframe(
                    excel_file,
                    excel_sheet_name,
                    xlsx_first_row_as_header=self.xlsx_first_row_as_header,
                    merged_duplicates=merged_duplicates,
                )
                grouped_headers = (
                    _grouped_xlsx_headers(df, excel_sheet_name, merged_duplicates)
                    or _numeric_xlsx_headers(df, excel_sheet_name, merged_duplicates)
                    if not self.xlsx_first_row_as_header else None
                )
                formulas = workbook_formulas.get(excel_sheet_name, {})
                if self.xlsx_first_row_as_header and len(df.index) and 0 not in df.index:
                    formulas = {row: cells for row, cells in formulas.items() if row != 0}
                if formulas:
                    # A formula without a cached value can be the only cell in
                    # a row or column that pandas omits from its value grid.
                    rows = df.index.union(formulas)
                    last_column = max(max(row) for row in formulas.values())
                    if last_column > len(df.columns):
                        from openpyxl.utils import get_column_letter
                        columns = _stable_header_labels(list(df.columns) + [
                            get_column_letter(i) for i in range(len(df.columns) + 1, last_column + 1)
                        ])
                    else:
                        columns = df.columns
                    df = df.reindex(index=rows, columns=columns, fill_value="")
                # Process each row in the DataFrame. The index is the 0-based
                # sheet row (rows are read from row 1 and skipped rows keep
                # their labels), so index + 1 is the row number users see.
                for row_index, row in df.iterrows():
                    page_content = []
                    # Build key-value pairs for non-empty values. A blank cell is
                    # read as "" (see _read_sheet_dataframe), so an empty row has
                    # no pairs and is skipped below.
                    try:
                        # Pandas retains the original zero-based index after
                        # the optional first-row header is removed.
                        excel_row_number = int(row_index) + 1
                    except (TypeError, ValueError):
                        excel_row_number = 0
                    row_formulas = formulas.get(excel_row_number - 1, {})
                    for column_index, (k, v) in enumerate(row.items(), start=1):
                        if (
                            excel_sheet_name,
                            excel_row_number,
                            column_index,
                        ) in merged_duplicates:
                            continue
                        formula = row_formulas.get(column_index)
                        if formula and not _is_image_function(v):
                            v = f"{v} [formula: {formula}]" if pd.notna(v) and v != "" else formula
                        if pd.notna(v) and v != "" and not _is_image_function(v):
                            label = ""
                            if grouped_headers and excel_row_number > grouped_headers[0]:
                                label = grouped_headers[1].get(column_index, "")
                            value = f"{label} = {v}" if label else v
                            page_content.append(f"{k}: {value}")

                    # Skip rows with no valid content
                    if not page_content:
                        continue

                    # Format row as comma-separated key-value pairs
                    content_row = ",".join(page_content) + "\n"
                    end += len(content_row)
                    text.append(content_row)

                    # Create a chunk for this row with position tracking
                    chunks.append(
                        Chunk(content=content_row, seq=len(chunks), start=start, end=end)
                    )
                    try:
                        row_number = int(row_index) + 1
                    except (TypeError, ValueError):
                        row_number = 0
                    if row_number > 0:
                        source_blocks.append(
                            {
                                "start": start,
                                "end": end,
                                "locator": {
                                    "type": "sheet",
                                    "sheet": str(excel_sheet_name),
                                    "row_start": row_number,
                                    "row_end": row_number,
                                },
                            }
                        )
                    start = end

        # Give each spreadsheet row its own manifest block. Generic blank-line
        # segmentation would merge the whole sheet into one block because rows
        # are intentionally newline-separated for backward-compatible output.
        content = "".join(text)
        manifest_blocks = []
        for seq, source in enumerate(source_blocks):
            row_start = int(source["start"])
            row_end = int(source["end"])
            locator = source["locator"]
            manifest_blocks.append(
                ParseBlock(
                    id=f"xlsx-row-{seq:06d}",
                    kind="table_row",
                    start=row_start,
                    end=row_end,
                    text=content[row_start:row_end],
                    status="completed",
                    route="excel.row",
                    locator=locator,
                    attributes={
                        "sheet": locator["sheet"],
                        "row_start": locator["row_start"],
                        "row_end": locator["row_end"],
                    },
                )
            )
        manifest = DocumentParseManifest(
            parser="builtin",
            file_name=self.file_name,
            file_type=self.file_type or "xlsx",
            blocks=manifest_blocks,
            report=ParseQualityReport(status="completed"),
        )
        rebuild_parse_report(manifest)
        return Document(
            content=content,
            chunks=chunks,
            source_blocks=source_blocks,
            parse_manifest=manifest,
        )


def _read_sheet_dataframe(
    excel_file: pd.ExcelFile,
    sheet_name: str,
    xlsx_first_row_as_header: bool = False,
    merged_duplicates: set[tuple[str, int, int]] | None = None,
) -> pd.DataFrame:
    """Read a worksheet into a DataFrame with stable column labels."""
    from openpyxl.utils import get_column_letter

    # Keep row 1 as data by default for both XLSX and legacy XLS. Users can
    # explicitly restore the historical behavior where row 1 supplies semantic
    # labels for every row.
    # keep_default_na=False: by default pandas reads a cell whose text is
    # "N/A", "NA", "NULL", "None", "NaN" or "n/a" as missing, and its pair is
    # dropped, though the cell says "not applicable" or "none". Blank cells are
    # then read as "", which parse_into_text skips like a missing value.
    # Preserve the cell types supplied by the engine. Column inference otherwise
    # turns text identifiers ("00123", "1e5") into numbers; iterrows can then
    # coerce a numeric row to floats and lose precision in long identifiers.
    df = excel_file.parse(
        sheet_name=sheet_name, header=None, keep_default_na=False, dtype=object
    )
    merged_duplicates = merged_duplicates or set()
    if xlsx_first_row_as_header and len(df.index) >= 2:
        header_values = df.iloc[0].tolist()
        for column_index in range(1, len(header_values) + 1):
            if (sheet_name, 1, column_index) in merged_duplicates:
                header_values[column_index - 1] = ""
        df.columns = _stable_header_labels(header_values)
        return df.iloc[1:].copy()

    df.columns = [get_column_letter(idx + 1) for idx in range(len(df.columns))]
    return df


def _grouped_xlsx_headers(df, sheet_name, duplicates):
    """Find adjacent group and period rows before a numeric data matrix."""
    if not duplicates or len(df.columns) < 4:
        return None
    for group_index in range(min(8, len(df) - 2)):
        groups = df.iloc[group_index].tolist()
        leaves = df.iloc[group_index + 1].tolist()
        next_row = df.iloc[group_index + 2].tolist()
        mapped = {}
        anchor = ""
        merged_groups = set()
        for col, (group, leaf, value) in enumerate(zip(groups, leaves, next_row), 1):
            if (sheet_name, group_index + 1, col) in duplicates:
                if anchor:
                    merged_groups.add(anchor)
            else:
                anchor = group.strip() if isinstance(group, str) else ""
            if col > 1 and anchor and isinstance(leaf, str) and leaf.strip() and not leaf.isnumeric():
                if isinstance(value, (int, float)) and not isinstance(value, bool):
                    mapped[col] = f"{anchor} / {' '.join(leaf.split())}"
        if len(merged_groups) >= 2 and len(mapped) >= len(df.columns) - 2:
            return group_index + 2, mapped
    return None


def _numeric_xlsx_headers(df, sheet_name, duplicates):
    """Identify a column label row above a largely numeric spreadsheet table."""
    if len(df.columns) < 4:
        return None
    for index in range(min(12, len(df) - 2)):
        row = df.iloc[index].tolist()
        lead = row[0]
        if not isinstance(lead, str) or not lead.strip() or len(lead.strip()) > 48:
            continue
        labels = {
            col: " ".join(value.split())
            for col, value in enumerate(row[1:], 2)
            if isinstance(value, str) and value.strip()
            and not value.strip().isnumeric() and (sheet_name, index + 1, col) not in duplicates
        }
        if len(labels) < max(3, (len(df.columns) - 1) // 2):
            continue
        nearby = df.iloc[index + 1:index + 6]
        numeric_rows = sum(
            sum(isinstance(data.iloc[col - 1], (int, float)) and not isinstance(data.iloc[col - 1], bool)
                for col in labels) >= max(3, (len(labels) + 1) // 2)
            for _, data in nearby.iterrows()
        )
        if numeric_rows < 2:
            continue
        if index > 0:
            previous = df.iloc[index - 1].tolist()
            group = ""
            for col, value in enumerate(previous[1:], 2):
                if (sheet_name, index, col) not in duplicates:
                    group = " ".join(value.split()) if isinstance(value, str) else ""
                # A merge starting in a column or continuing into it is a group.
                if group and col in labels and (
                    (sheet_name, index, col) in duplicates or (sheet_name, index, col + 1) in duplicates
                ):
                    labels[col] = f"{group} / {labels[col]}"
        return index + 1, labels
    return None


def _xlsx_structure(content: bytes) -> tuple[set[tuple[str, int, int]], dict]:
    """Read horizontal merge positions and original formula expressions.

    The XLSX normalizer expands merged values before pandas reads them. Keep
    that useful behavior for vertical merges, but avoid repeating a merged
    title or group heading once for every covered column in searchable text.
    """
    if detect_excel_format(content) != "xlsx":
        return set(), {}
    try:
        from openpyxl import load_workbook

        workbook = load_workbook(BytesIO(content), read_only=False, data_only=False)
        try:
            duplicates: set[tuple[str, int, int]] = set()
            formulas = {}
            for worksheet in workbook.worksheets:
                for merged_range in worksheet.merged_cells.ranges:
                    if merged_range.min_row != merged_range.max_row:
                        continue
                    for column_index in range(
                        merged_range.min_col + 1, merged_range.max_col + 1
                    ):
                        duplicates.add((worksheet.title, merged_range.min_row, column_index))
                # The loaded, sparse cells avoid iterating enormous formatted
                # ranges whose blank cells carry no formula or cached value.
                for cell in worksheet._cells.values():
                    if cell.data_type != "f":
                        continue
                    value = cell.value if isinstance(cell.value, str) else getattr(cell.value, "text", None)
                    if value and not _is_image_function(value):
                        formulas.setdefault(worksheet.title, {}).setdefault(cell.row - 1, {})[cell.column] = value
            return duplicates, formulas
        finally:
            workbook.close()
    except Exception as error:
        logger.debug("Unable to inspect XLSX structure: %s", error)
        return set(), {}


def _stable_header_labels(values: List[object]) -> List[str]:
    """Build non-empty, unique labels from an explicitly selected header row."""
    from openpyxl.utils import get_column_letter

    labels: List[str] = []
    used_labels: set[str] = set()
    counts: dict[str, int] = {}
    for index, value in enumerate(values, start=1):
        label = ""
        if pd.notna(value) and not _is_image_function(value):
            label = str(value).strip()
        if not label:
            label = get_column_letter(index)

        count = counts.get(label, 0) + 1
        unique_label = label if count == 1 else f"{label}_{count}"
        while unique_label in used_labels:
            count += 1
            unique_label = f"{label}_{count}"
        counts[label] = count
        used_labels.add(unique_label)
        labels.append(unique_label)
    return labels


def _parse_bool(value: Any) -> bool:
    if isinstance(value, bool):
        return value
    return str(value).strip().lower() in {"1", "true", "yes", "on"}


def _parse_optional_bool(value: Any) -> bool | None:
    """Parse a tri-state parser override; None keeps the deployment default."""
    if value is None:
        return None
    if isinstance(value, bool):
        return value
    text = str(value).strip().lower()
    if not text:
        return None
    return text in {"1", "true", "yes", "y", "on"}


def _prepare_xlsx_bytes(data: bytes, percent_as_text: bool | None = None) -> bytes:
    repaired = repair_xlsx_bytes(data)
    if repaired is not None:
        data = repaired
    readable = strip_unreadable_ranges_xlsx(data)
    if readable is not None:
        data = readable
    try:
        return fill_merged_cells_xlsx(data, percent_as_text=percent_as_text)
    except TypeError:
        # A non-conforming styles.xml (empty/malformed fills) makes openpyxl's
        # load_workbook raise before pandas ever sees the file (#3637).
        # sanitize_xlsx_styles returns None when the fills are clean, in which
        # case the TypeError has a different cause and must propagate.
        sanitized = sanitize_xlsx_styles(data)
        if sanitized is None:
            raise
        return fill_merged_cells_xlsx(sanitized, percent_as_text=percent_as_text)


def _open_excel_file(
    content: bytes,
    file_type: str | None = None,
    percent_as_text: bool | None = None,
) -> pd.ExcelFile:
    """Open an Excel workbook with explicit engine selection and fallbacks."""
    data = content
    converted_via_soffice = False

    while True:
        ext = detect_excel_format(data)
        if ext is None:
            if converted_via_soffice:
                raise ValueError(
                    "Excel file format cannot be determined, you must specify an engine manually."
                )
            try:
                data = normalize_excel_bytes(data, file_type=file_type)
            except ValueError as exc:
                raise ValueError(
                    "Excel file format cannot be determined, you must specify an engine manually."
                ) from exc
            converted_via_soffice = True
            continue

        if ext == "ods":
            converted = convert_excel_to_xlsx_bytes(data, suffix=".ods")
            if converted:
                data = converted
                continue

        engine = engine_for_format(ext)
        if ext == "xlsx":
            data = _prepare_xlsx_bytes(data, percent_as_text=percent_as_text)
            engine = "openpyxl"
        try:
            return pd.ExcelFile(BytesIO(data), engine=engine)
        except ImportError as exc:
            raise ValueError(
                f"Excel engine {engine!r} is not available for .{ext} files"
            ) from exc
        except KeyError as exc:
            if "sharedStrings.xml" not in str(exc) or engine != "openpyxl":
                raise
            repaired = repair_xlsx_bytes(data)
            if repaired is None:
                raise
            logger.info("Repaired XLSX sharedStrings packaging before parse")
            data = _prepare_xlsx_bytes(repaired, percent_as_text=percent_as_text)
            continue
        except ValueError as exc:
            if (
                converted_via_soffice
                or (
                    "cannot be determined" not in str(exc)
                    and (file_type or "").lstrip(".").lower() != "et"
                )
            ):
                raise
            try:
                data = normalize_excel_bytes(content, file_type=file_type)
            except ValueError:
                raise
            converted_via_soffice = True
            continue
        except Exception as exc:
            if converted_via_soffice or (file_type or "").lstrip(".").lower() != "et":
                raise
            converted = convert_excel_to_xlsx_bytes(content, suffix=".et")
            if not converted or detect_excel_format(converted) is None:
                raise exc
            data = converted
            converted_via_soffice = True
            continue


if __name__ == "__main__":
    # Example usage: Parse an Excel file and display results
    logging.basicConfig(level=logging.DEBUG)

    # Specify the path to your Excel file
    your_file = "/path/to/your/file.xlsx"
    parser = ExcelParser()
    
    # Read and parse the Excel file
    with open(your_file, "rb") as f:
        content = f.read()
        document = parser.parse_into_text(content)
        
        # Display the full document content
        logger.error(document.content)

        # Display the first chunk as an example
        for chunk in document.chunks:
            logger.error(chunk.content)
            break  # Only show the first chunk
