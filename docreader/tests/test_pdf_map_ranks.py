from docreader.parser.pdf_map_ranks import _assign_names, _contains_point, _edge_distance, map_rank_profile


def test_boundary_contains_glyph_but_near_border_remains_distinguishable():
    outline = [(0, 0), (6, 0), (6, 3), (3, 3), (3, 8), (0, 8)]
    assert _contains_point(outline, 2, 6)
    assert not _contains_point(outline, 5, 6)
    assert _edge_distance(outline, 2.9, 5) < 0.65


def test_map_rejects_an_ambiguous_outline_instead_of_using_rank_or_row_order():
    ranks = [
        ("40", (10, 10, 11, 11), (0, 0, 40, 40)),
        ("31", (60, 60, 61, 61), (50, 50, 100, 100)),
        ("77", (70, 70, 71, 71), (50, 50, 100, 100)),
    ]
    template = {
        "AL": (0, 0, .4, .4),
        "TX": (.5, .5, 1, 1),
        "AR": (.505, .5, 1, 1),
    }
    assert _assign_names(ranks, template) == {"AL": ranks[0]}


def test_unreviewed_pdf_does_not_activate_the_named_reference():
    assert map_rank_profile(b"other PDF content") is None
