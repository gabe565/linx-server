const base = window.config.site_path.replace(/\/+$/, "");

export const ApiPath = (path = "") => {
  const u = new URL(path, window.location.origin);
  if (path.match(/^\//)) {
    u.pathname = base + u.pathname;
  }
  return u.toString();
};

/**
 * Keeps a filename from changing which path is requested.
 * Other characters are left alone since the server doesn't decode all of them.
 */
export const escapeFilename = (name: string) => name.replace(/[%/\\?#]/g, encodeURIComponent);
