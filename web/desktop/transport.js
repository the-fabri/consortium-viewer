// The window uses Wails' in-process IPC. No browser cookies or listener.
const viewerTransport = desktopTransport(() => import('/wails/runtime.js'));

function desktopTransport(runtime) {
  const service = 'github.com/the-fabri/consortium-viewer/internal/viewer.Session.';

  return {
    async updates(request) {
      const { Call } = await runtime();
      return Call.ByName('github.com/the-fabri/consortium-viewer/internal/updates.Checker.Check', request);
    },

    async openRelease(url) {
      const { Browser } = await runtime();
      await Browser.OpenURL(url);
    },

    async request(action, generation, body, signal) {
      const { Call } = await runtime();
      signal?.throwIfAborted();
      const call = Call.ByName(service + action, generation, ...(body ? [body] : []));
      const cancel = () => call.cancel();
      signal?.addEventListener('abort', cancel, { once: true });
      try {
        return await call;
      } finally {
        signal?.removeEventListener('abort', cancel);
      }
    },

    async observe(generation, signal) {
      const { Stream } = await runtime();
      signal.throwIfAborted();
      return new Promise((resolve, reject) => {
        const stream = Stream('observe');
        let source;
        const close = () => {
          // A closing page can no longer receive the stream's close event.
          if (!source) reject(new Error('Observation cancelled.'));
          stream.close();
        };
        signal.addEventListener('abort', close, { once: true });
        stream.onopen = () => stream.send(JSON.stringify(generation));
        stream.onmessage = ({ data }) => {
          if (signal.aborted || stream.readyState !== stream.OPEN) return;
          if (source) {
            source.enqueue(new Uint8Array(data));
            return;
          }
          // The first frame reports the host's stream status, including
          // authentication failures. Only successful streams carry SSE.
          try {
            const reply = JSON.parse(new TextDecoder().decode(data));
            if (reply.status !== 200) {
              resolve(reply);
              close();
              return;
            }
            const body = new ReadableStream({
              start(controller) { source = controller; },
              cancel() { source = null; close(); },
            });
            resolve({ status: reply.status, body });
          } catch (err) {
            reject(err);
            close();
          }
        };
        stream.onclose = () => {
          signal.removeEventListener('abort', close);
          if (source) source.close();
          else reject(new Error('Observation stream closed before connecting.'));
        };
      });
    },
  };
}
