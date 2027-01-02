// Reply files are stored as Files so a browser can reopen a question draft
// without expanding its attachments into the much smaller localStorage slot.
async function responseFiles<T>(mode: IDBTransactionMode, access: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> {
  const database = await new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open("highbay-response-files", 1);
    request.onupgradeneeded = () => { request.result.createObjectStore("files"); };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
  try {
    return await new Promise<T>((resolve, reject) => {
      const transaction = database.transaction("files", mode);
      const result = access(transaction.objectStore("files"));
      transaction.oncomplete = () => resolve(result.result);
      transaction.onabort = () => reject(transaction.error);
    });
  } finally {
    database.close();
  }
}

export async function readResponseFiles(key: string): Promise<File[]> {
  const value: unknown = await responseFiles("readonly", (files) => files.get(key));
  if (!Array.isArray(value) || !value.every((file): file is File => file instanceof File)) {
    throw new Error("The reply files are unavailable.");
  }
  return value;
}

export async function writeResponseFiles(key: string, value: File[]): Promise<void> {
  await responseFiles("readwrite", (files) => files.add(value, key));
}

export async function removeResponseFiles(key: string): Promise<void> {
  await responseFiles("readwrite", (files) => files.delete(key));
}
