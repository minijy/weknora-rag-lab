from docreader.parser.pdf_figure_layout import Graphic, figure_box, prose_columns


def _line(text, bounds):
    return {"text": text, "bbox": bounds}


def test_composite_photos_keep_both_panels():
    caption = _line("Figure 3. Before and after", (46, 74, 300, 84))
    panels = [Graphic((48, 96, 276, 248), "image"), Graphic((289, 96, 520, 248), "image")]

    left, bottom, right, top = figure_box(caption, [caption], panels, [], [], 600, 800)

    assert left < 48 and right > 520
    assert 84 < bottom < 96 and top > 248


def test_map_keeps_insets_and_rank_key_without_next_column():
    caption = _line("Figure 4. Regional ranks", (45, 45, 286, 55))
    graphics = [
        Graphic((70, 220, 270, 371), "path"),
        Graphic((239, 210, 376, 365), "path"),
        Graphic((45, 158, 93, 207), "path"),
        Graphic((102, 153, 129, 176), "path"),
        Graphic((378, 173, 400, 187), "path"),
    ]
    lines = [
        _line("EXPLANATION", (197, 132, 270, 143)),
        _line("Map regions and the baseline used in the comparison", (130, 119, 324, 129)),
        _line("Includes the islands where measurements were reported", (130, 108, 324, 118)),
        _line("The colours correspond to the ranks shown below", (130, 97, 324, 107)),
        _line("Rank", (203, 81, 231, 92)),
        _line("1–7  8–17  18–24  25–30", (131, 62, 326, 74)),
        *[_line("Unrelated text belongs to the adjacent document column", (411, y, 548, y + 9))
          for y in (180, 192, 204, 216)],
    ]
    left, bottom, right, top = figure_box(
        caption, [caption], graphics, lines, prose_columns(lines), 600, 800
    )

    assert left <= 45 and 400 <= right < 411
    assert 55 < bottom < 62 and top >= 371


def test_external_legend_and_frame_survive_a_short_curve():
    caption = _line("Figure 5. Observed relationship", (66, 101, 277, 110))
    graphics = [
        Graphic((82, 142, 400, 302), "frame"),
        Graphic((90, 155, 163, 270), "path"),
    ]
    lines = [
        _line("EXPLANATION", (471, 260, 521, 270)),
        *[_line("Observed relationship during the period below", (443, y, 553, y + 9))
          for y in (219, 231, 243)],
    ]

    left, bottom, right, top = figure_box(
        caption, [caption], graphics, lines, prose_columns(lines), 600, 800
    )

    assert left < 82 and right > 553
    assert bottom < 142 and top > 302


def test_plot_does_not_override_a_body_column_crossing_the_frame():
    caption = _line("Figure 2. A graphic close to the body", (64, 92, 343, 104))
    graphics = [Graphic((80, 120, 355, 275), "path")]
    lines = [_line("Unrelated running prose in a separate text paragraph", (300, y, 478, y + 10))
             for y in (166, 179, 192, 205)]
    assert figure_box(caption, [caption], graphics, lines, prose_columns(lines), 600, 800) is None
