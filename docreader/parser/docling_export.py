"""Export recognized visible Docling content without discarding page furniture."""


def _value(value):
    return getattr(value, 'value', value)


def visible_items(doc):
    # Furniture may live under its own root in this Docling schema. Requesting
    # its layer alone on the body root is insufficient. Deduplicate by identity,
    # never by text: equal words on different pages are different evidence.
    items, seen = [], set()
    for root in (doc.body, getattr(doc, 'furniture', None)):
        if root is None:
            continue
        for item, _ in doc.iterate_items(root=root, included_content_layers={'body', 'furniture'}):
            key = item.self_ref
            if key not in seen and _value(item.content_layer) in ('body', 'furniture'):
                seen.add(key)
                items.append(item)

    def order(entry):
        index, item = entry
        page = min((p.page_no for p in item.prov), default=10**9)
        label = _value(item.label)
        # Retain engine reading order for body/multicolumn content. Only put
        # recognized headers before and footers after that page's body.
        band = -1 if label == 'page_header' else 1 if _value(item.content_layer) == 'furniture' else 0
        return page, band, index

    return [item for _, item in sorted(enumerate(items), key=order)]


def export_document(doc):
    parts, blocks, review_only, pictures, offset = [], [], [], [], 0
    for item in visible_items(doc):
        label = _value(item.label)
        if label == 'picture':
            for prov in item.prov:
                page = doc.pages[prov.page_no]
                box = prov.bbox.to_top_left_origin(page.size.height)
                pictures.append({'page': prov.page_no, 'bbox': [box.l/page.size.width, box.t/page.size.height, box.r/page.size.width, box.b/page.size.height]})
        if label == 'table':
            grid = [['' for _ in range(item.data.num_cols)] for _ in range(item.data.num_rows)]
            for cell in item.data.table_cells:
                grid[cell.start_row_offset_idx][cell.start_col_offset_idx] = cell.text.replace('\n', ' ').replace('|', '\\|')
            rows = ['| ' + ' | '.join(row) + ' |' for row in grid]
            if rows:
                rows.insert(1, '| ' + ' | '.join(['---'] * item.data.num_cols) + ' |')
            text = '\n'.join(rows)
        else:
            text = getattr(item, 'text', '')
        if not text:
            continue
        # A footer consisting solely of its own Arabic page ordinal is not
        # document prose. Preserve it for source review, outside indexed text.
        number_prov = item.prov[0] if len(item.prov) == 1 else None
        number_box = number_prov.bbox.to_top_left_origin(doc.pages[number_prov.page_no].size.height) if number_prov else None
        if (label == 'page_footer' and text.strip().isdecimal() and number_prov
                and int(text.strip()) == number_prov.page_no
                and number_box.t / doc.pages[number_prov.page_no].size.height > .88):
            size = doc.pages[number_prov.page_no].size
            review_only.append({'text': text, 'kind': 'page_number', 'locator': {
                'type':'pdf','page':number_prov.page_no,
                'bbox':[number_box.l/size.width,number_box.t/size.height,number_box.r/size.width,number_box.b/size.height]},
                'attributes':{'docling_label':label,'content_layer':_value(item.content_layer),'indexing':'excluded_page_number'}})
            continue
        if parts:
            offset += 2
        start = offset
        parts.append(text)
        offset += len(text)
        attrs = {'docling_label': label, 'content_layer': _value(item.content_layer)}
        if label == 'table':
            widths = []
            for col in range(item.data.num_cols):
                cells = [cell for cell in item.data.table_cells if cell.start_col_offset_idx == col and cell.end_col_offset_idx == col+1 and getattr(cell, 'bbox', None)]
                widths.append(max((abs(cell.bbox.r-cell.bbox.l) for cell in cells), default=0))
            if widths and all(width > 0 for width in widths):
                attrs['table_column_widths'] = [width/sum(widths) for width in widths]
        for prov in item.prov:
            page = doc.pages[prov.page_no]
            bbox = prov.bbox.to_top_left_origin(page.size.height)
            blocks.append({'start': start, 'end': offset, 'attributes': dict(attrs), 'locator': {
                'type': 'pdf', 'page': prov.page_no,
                'bbox': [bbox.l/page.size.width, bbox.t/page.size.height, bbox.r/page.size.width, bbox.b/page.size.height],
            }})
    return {'content': '\n\n'.join(parts), 'source_blocks': blocks, 'pages': len(doc.pages), 'review_only_blocks': review_only, 'picture_regions': pictures}
