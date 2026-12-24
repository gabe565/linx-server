import DOMPurify, { type Config } from "dompurify";

// Based on GitHub's allowlist, plus what our Markdown extensions generate.
// https://github.com/gjtorikian/html-pipeline/blob/main/lib/html_pipeline/sanitization_filter.rb
const untrustedConfig: Config = {
  ALLOWED_TAGS: (
    "h1 h2 h3 h4 h5 h6 br b i strong em a pre code img tt div ins del sup sub p picture ol ul " +
    "table thead tbody tfoot blockquote dl dt dd kbd q samp var hr ruby rt rp li tr td th s strike " +
    "summary details caption figure figcaption abbr bdo cite dfn mark small source span time wbr " +
    "input svg path"
  ).split(" "),
  ALLOWED_ATTR: (
    "href src srcset media alt title align valign width height border colspan rowspan headers scope " +
    "span start value type checked disabled open cite datetime dir lang id name loading class " +
    "viewbox d"
  ).split(" "),
  ALLOW_DATA_ATTR: false,
};

// Other classes could use the site's own styles to cover the page
const allowedClass = /^(hljs|hljs-.+|language-.+|[a-z]+_+|markdown-alert.*|octicon.*|mr-2)$/;

/** Sanitizes HTML from the site's owner. Scripts are removed, but forms and styles are kept. */
export const sanitizeTrusted = (html: string) =>
  DOMPurify.sanitize(html, { RETURN_DOM: true }) as HTMLElement;

/** Sanitizes HTML from uploads, so that it can't imitate or cover the page. */
export const sanitizeUntrusted = (html: string) => {
  const root = DOMPurify.sanitize(html, { ...untrustedConfig, RETURN_DOM: true }) as HTMLElement;
  for (const el of root.querySelectorAll("[class]")) {
    el.classList.remove(...[...el.classList].filter((name) => !allowedClass.test(name)));
  }
  // Task lists only need disabled checkboxes
  for (const input of root.querySelectorAll("input:not([type='checkbox'][disabled])")) {
    input.remove();
  }
  return root;
};
