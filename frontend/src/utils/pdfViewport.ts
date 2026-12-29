/** Position within a PDF page, independent of pane pixel dimensions. */
export interface PdfViewport { page: number; y: number; x: number; zoom: number; token?: number }
