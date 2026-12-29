// Browser transport. The HTTP-only cookie never enters the UI.
const viewerTransport = (() => {
  const routes = {
    Status: ['GET', '/api/session'],
    Connect: ['POST', '/api/session'],
    Disconnect: ['DELETE', '/api/session'],
    History: ['POST', '/api/observe/history'],
    Participate: ['POST', '/api/participate'],
  };

  function headers(generation) {
    return generation ? { 'X-Viewer-Generation': generation } : {};
  }

  async function jsonReply(response) {
    const text = await response.text();
    let body;
    try {
      body = JSON.parse(text);
    } catch {
      if (response.ok) throw new Error('Invalid or incomplete response.');
    }
    return { status: response.status, body };
  }

  return {
    async updates(request) {
      const response = await fetch('/api/updates', {
        method: 'POST', credentials: 'omit',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(request),
      });
      if (!response.ok) throw new Error('Update service unavailable.');
      return response.json();
    },

    async request(action, generation, body, signal) {
      const [method, url] = routes[action];
      const response = await fetch(url, {
        method, signal, credentials: 'same-origin',
        headers: {
          Accept: 'application/json', ...headers(generation),
          ...(body ? { 'Content-Type': 'application/json' } : {}),
        },
        ...(body ? { body: JSON.stringify(body) } : {}),
      });
      return jsonReply(response);
    },

    async observe(generation, signal) {
      const response = await fetch('/api/observe/stream', {
        method: 'GET', signal, credentials: 'same-origin',
        headers: { Accept: 'text/event-stream', ...headers(generation) },
      });
      if (!response.ok) return jsonReply(response);
      return { status: response.status, body: response.body };
    },
  };
})();
