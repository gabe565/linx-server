const InertTypes = /^(image|audio|video)\/(?!.*xml)|^application\/pdf$/;

const readAsDataURL = (blob: Blob) =>
  new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result as string);
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(blob);
  });

const withType = (blob: Blob, type: string) => blob.slice(0, blob.size, type);

/**
 * Creates URLs for untrusted content. A blob URL shares the site's origin, so
 * types that can run scripts must never keep their type when used in one.
 */
export const createUntrustedURLs = async (blob: Blob) => {
  const download = URL.createObjectURL(withType(blob, "application/octet-stream"));
  let display = download;
  if (InertTypes.test(blob.type)) {
    display = URL.createObjectURL(blob);
  } else if (blob.type.startsWith("image/svg+xml")) {
    // Data URLs have an opaque origin
    display = await readAsDataURL(withType(blob, "image/svg+xml"));
  }

  const revoke = () => {
    URL.revokeObjectURL(download);
    URL.revokeObjectURL(display);
  };
  return { display, download, revoke };
};
