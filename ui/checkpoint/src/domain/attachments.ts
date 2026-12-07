// These helpers encode the files selected by the person for generated browser requests.
import type { TeamMessageAttachment } from "../types";

const maxFiles = 5;
const maxFileBytes = 5 * 1024 * 1024;

// encodeAttachments gives both composers the file payload the generated routes accept.
export function encodeAttachments(files: File[]): Promise<TeamMessageAttachment[]> {
  return Promise.all(files.map(async (file) => ({
      name: file.name,
      media_type: file.type || "application/octet-stream",
      data: bytesToBase64(await readFileBytes(file)),
  })));
}

// attachmentError explains which file selection cannot be submitted.
export function attachmentError(current: File[], added: File[]): string | null {
  if (current.length + added.length > maxFiles) return "Attach up to five files.";
  const invalid = added.find((file) => file.size === 0 || file.size > maxFileBytes);
  if (invalid === undefined) return null;
  return invalid.size === 0 ? `${invalid.name} is empty.` : `${invalid.name} is larger than 5 MiB.`;
}

// readFileBytes reads the selection the browser grants to this upload.
function readFileBytes(file: File): Promise<Uint8Array> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      if (reader.result instanceof ArrayBuffer) resolve(new Uint8Array(reader.result));
      else reject(new Error("The selected file did not return bytes."));
    };
    reader.onerror = () => reject(reader.error);
    reader.onabort = () => reject(new Error("Reading the selected file was interrupted."));
    reader.readAsArrayBuffer(file);
  });
}

// formatBytes shows the size next to a selected or saved file.
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}

// bytesToBase64 encodes binary input for generated JSON requests.
export function bytesToBase64(bytes: Uint8Array): string {
  let binary = "";
  const chunk = 0x8000;
  for (let offset = 0; offset < bytes.length; offset += chunk) {
    const slice = bytes.subarray(offset, offset + chunk);
    for (let i = 0; i < slice.length; i++) {
      binary += String.fromCharCode(slice[i]);
    }
  }
  return btoa(binary);
}
