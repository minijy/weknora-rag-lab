import DOMPurify from 'dompurify'

/** Readable uploaded HTML, with no executable content or remote resources. */
export function renderHtmlDocument(html: string): string {
  return DOMPurify.sanitize(html, {
    USE_PROFILES: { html: true },
    FORBID_TAGS: ['script', 'style', 'iframe', 'object', 'embed', 'form', 'input', 'button', 'meta', 'link', 'base', 'img', 'video', 'audio', 'source'],
    FORBID_ATTR: ['style', 'src', 'srcset', 'href', 'target', 'download', 'action', 'formaction', 'background'],
    ALLOW_DATA_ATTR: false,
  })
}
