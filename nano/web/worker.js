// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

importScripts('wasm_exec.js');

const go = new Go();
async function start() {
  const response = await fetch('nano.wasm');
  if (!response.ok) throw new Error('Could not load the Nano runtime');
  const { instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject);
  await go.run(instance);
}

self.onmessage = async ({ data }) => {
  try {
    const path = 'assistant-nano.snapshot';
    let result;
    if (data.type === 'run') {
      result = await self.nanoStep(data.script);
    } else if (data.type === 'save') {
      const root = await navigator.storage.getDirectory();
      const handle = await root.getFileHandle(path, { create: true });
      const file = await handle.createWritable();
      await file.write(await self.nanoSave());
      await file.close();
    } else if (data.type === 'load') {
      const root = await navigator.storage.getDirectory();
      const handle = await root.getFileHandle(path);
      const file = await handle.getFile();
      await self.nanoRestore(new Uint8Array(await file.arrayBuffer()));
    }
    postMessage({ type: data.type, result });
  } catch (error) {
    postMessage({ type: data.type, error: error.message });
  }
};
start().catch(error => postMessage({ type: 'boot', error: error.message }));
