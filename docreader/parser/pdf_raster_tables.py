"""Locate conservative review candidates in visibly ruled raster tables."""

from bisect import bisect_right

import cv2
import numpy as np


def _bands(positions):
    groups = np.split(positions, np.where(np.diff(positions) > 1)[0] + 1)
    return [group for group in groups if len(group)]


def _candidate_grid(ink, rules):
    height, _ = ink.shape
    if not 3 <= len(rules) <= 25:
        return None
    row_edges = [y for y, _, _ in rules]
    left = int(np.median([x0 for _, x0, _ in rules]))
    right = int(np.median([x1 for _, _, x1 in rules]))
    if min(np.diff(row_edges)) < max(8, height * 0.012):
        return None
    table = ink[row_edges[0]:row_edges[-1] + 1, left:right].astype(np.uint8)
    vertical = cv2.morphologyEx(table, cv2.MORPH_OPEN,
                                np.ones((max(12, table.shape[0] // 5), 1), dtype=np.uint8))
    columns = _bands(np.flatnonzero(vertical.sum(axis=0) >= table.shape[0] * 0.70))
    inner = [left + int(np.median(band)) for band in columns if
             len(band) <= table.shape[1] * 0.025 and
             table.shape[1] * 0.08 <= np.median(band) <= table.shape[1] * 0.92]
    if not 1 <= len(inner) <= 5:
        return None
    col_edges = [left, *inner, right]
    if min(np.diff(col_edges)) < max(12, table.shape[1] * 0.06):
        return None
    return row_edges, col_edges


def _grid(image):
    width, height = image.size
    if min(width, height) < 128:
        return None
    ink = np.asarray(image.convert("L")) < 215
    horizontal = cv2.morphologyEx(ink.astype(np.uint8), cv2.MORPH_OPEN,
                                  np.ones((1, max(16, width // 8)), dtype=np.uint8))
    bands = _bands(np.flatnonzero(horizontal.sum(axis=1) >= width * 0.54))
    groups = []
    tolerance = max(3, width * 0.006)
    for band in bands:
        if len(band) > height * 0.02:
            continue
        span = np.flatnonzero(horizontal[band].any(axis=0))
        rule = int(np.median(band)), int(span[0]), int(span[-1]) + 1
        for group in groups:
            _, left, right = group[0]
            if abs(rule[1] - left) <= tolerance and abs(rule[2] - right) <= tolerance:
                group.append(rule)
                break
        else:
            groups.append([rule])
    for group in sorted(groups, key=len, reverse=True):
        if grid := _candidate_grid(ink, group):
            return grid
    return None


def raster_table_review_rows(image, lines):
    """Return OCR rows for human confirmation, separate from searchable text."""
    grid = _grid(image)
    if not grid:
        return []
    row_edges, col_edges = grid
    width, height = image.size
    cells = [[[] for _ in col_edges[:-1]] for _ in row_edges[:-1]]
    ambiguous = set()
    for y, x0, x1, text, y0, y1 in lines:
        x = (x0 + x1) / 2
        row, col = bisect_right(row_edges, y) - 1, bisect_right(col_edges, x) - 1
        if not (0 <= row < len(cells) and 0 <= col < len(cells[row])):
            continue
        if x0 < col_edges[col] - 2 or x1 > col_edges[col + 1] + 2 or y0 < row_edges[row] - 2 or y1 > row_edges[row + 1] + 2:
            ambiguous.add(row)
            continue
        cells[row][col].append((y, x0, text))
    candidates = []
    for index, row in enumerate(cells):
        if index in ambiguous:
            continue
        parts = [" ".join(text for _, _, text in sorted(entries)) for entries in row]
        if sum(bool(part) for part in parts) < 2:
            continue
        source_cells = [{
            "text": text,
            "bbox": [left / width, row_edges[index] / height, right / width, row_edges[index + 1] / height],
        } for left, right, text in zip(col_edges[:-1], col_edges[1:], parts, strict=True)]
        candidates.append({
            "text": (" | ".join(parts))[:1500],
            "bbox": [col_edges[0] / width, row_edges[index] / height,
                     col_edges[-1] / width, row_edges[index + 1] / height],
            "cells": source_cells,
        })
    return candidates if len(candidates) >= 2 else []
