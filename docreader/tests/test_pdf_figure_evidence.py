from docreader.models.document import Document
from docreader.parser.parse_manifest import finalize_parse_manifest
from docreader.parser.pdf_figure_evidence import corroborate_package_labels, printed_figure_evidence
import json


def test_rank_map_keeps_explicit_callouts_and_holds_the_rest_for_review():
    figure = printed_figure_evidence(
        "Figure 8. Statewide streamflow ranks",
        ["Rank", "MA(79)", "AZ", "85", "DC (20)", "MD (14)", "MD (63)"],
    )
    assert figure["printed_callouts"] == {"MA": "79", "DC": "20"}
    assert figure["review_reason"] == "map_spatial_rank_unverified"
    path = "images/map.jpg"
    doc = Document(content=f"![map]({path})", images={path: "image"},
                   metadata={"pdf_figure_evidence": json.dumps({path: figure})})
    manifest = finalize_parse_manifest(doc).parse_manifest
    assert manifest.blocks[0].status == "manual_review"
    assert "map_spatial_rank_unverified" in [issue.code for issue in manifest.report.issues]


def test_visually_ambiguous_package_alias_requires_source_corroboration():
    figure = printed_figure_evidence("Figure 1. Thermal resistance", ["T0-46", "T0-92", "R0-72"])
    corroborate_package_labels({"chart": figure}, "The TO-46 package is available. T0-92 is pictured.")
    assert figure["canonical_labels"] == {"T0-46": "TO-46"}
    assert figure["review_reason"] == "package_label_unverified"


def test_generic_numbers_do_not_route_timing_chart_as_rank_map():
    assert not printed_figure_evidence("Figure 2. Timing diagram", ["Rank", "10", "20", "30"])
