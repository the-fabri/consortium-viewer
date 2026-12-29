// Standard-library tests of app.js event handlers, using an in-memory DOM
// and controlled fetch responses. These do not run a browser or open sockets.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const vm = require('node:vm');

const browserTransport = readFileSync(join(__dirname, 'static/transport.js'), 'utf8');
const updatePanel = readFileSync(join(__dirname, 'static/updates.js'), 'utf8');
const source = readFileSync(join(__dirname, 'static/app.js'), 'utf8');
const html = readFileSync(join(__dirname, 'static/index.html'), 'utf8');
const tick = () => new Promise(resolve => setImmediate(resolve));
const json = (data, status = 200) => new Response(JSON.stringify(data), { status });
const dm = (id) => ({ kind: 'dm', id: String(id), from: 'peer', preview: 'preview', acknowledged_at: null });
const sent = { id: '11111111-1111-4111-8111-111111111111', state: 'manual' };

class Element {
  constructor() {
    this.value = '';
    this.textContent = '';
    this.dataset = {};
    this.handlers = {};
    this.classes = new Set();
    this.classList = {
      add: name => this.classes.add(name),
      remove: name => this.classes.delete(name),
      toggle: (name, on) => on ? this.classes.add(name) : this.classes.delete(name),
    };
  }
  get hidden() { return this.classes.has('hidden'); }
  addEventListener(type, handler) { this.handlers[type] = handler; }
  fire(type) { return this.handlers[type]({ preventDefault() {} }); }
  append() {}
  setAttribute() {}
  removeAttribute(name) { delete this[name]; }
  focus() {}
}

async function app(onUpdate = () => json({ version: 'devel', disabled: true })) {
  const elements = new Map();
  const context = vm.createContext({
    document: {
      getElementById(id) {
        assert.ok(html.includes(`id="${id}"`), `missing element ${id}`);
        if (!elements.has(id)) elements.set(id, new Element());
        return elements.get(id);
      },
      createElement: () => new Element(),
      createDocumentFragment: () => new Element(),
      createTextNode: () => new Element(),
      querySelectorAll: () => [],
    },
    window: { addEventListener() {}, clearTimeout() {}, setTimeout() {} },
    AbortController, TextDecoder,
    fetch: async (url, options) => url === '/api/updates' ? onUpdate(options) : json({ connected: false }),
  });
  vm.runInContext(browserTransport, context, { filename: 'transport.js' });
  vm.runInContext(updatePanel, context, { filename: 'updates.js' });
  vm.runInContext(source, context, { filename: 'app.js' });
  await tick();
  return Object.assign(context, vm.runInContext('({ state, els })', context));
}

function joined(c) {
  c.attachConnection({ connected: true, generation: 'a' });
  c.state.streamStatus = 'Connected';
  c.state.snapshot = { name: 'alpha', can_participate: true, observer_count: 1 };
  c.state.members = [{ alias: 'peer', id: 'p' }];
  Object.assign(c.state.human, {
    membershipKnown: true, memberId: 'me', alias: 'editor', consortium: 'alpha',
    selectedRecipientId: 'p', selectedRecipientAlias: 'peer', inboxItems: [dm(1)],
  });
  c.renderHumanPane();
  c.updateTopbar();
}

test('a stale tab cannot join or delete the replacement session', async () => {
  const c = await app();
  joined(c);
  c.resetHumanState();
  c.state.human.membershipKnown = true;
  c.els.inputAlias.value = 'editor';
  const requests = [];
  c.fetch = async (url, req) => {
    requests.push([req.method, url, req.headers['X-Viewer-Generation']]);
    return json({ error: 'changed' }, 409);
  };
  await c.els.joinForm.fire('submit');
  assert.deepEqual(requests, [['POST', '/api/participate', 'a']]);
  assert.equal(c.state.connected, false);
  assert.ok(c.els.workspaceView.hidden);
  assert.match(c.els.connectError.textContent, /another tab/);
});

test('a replaced cookie closes the old workspace instead of adopting the new generation', async () => {
  const c = await app();
  joined(c);
  c.els.inputDmBody.value = 'draft for alpha';
  const controller = new AbortController();
  c.state.streamAbort = controller;
  const requests = [];
  c.fetch = async (url, req) => {
    requests.push([req.method, url, req.headers['X-Viewer-Generation']]);
    return json({ error: 'changed' }, 409);
  };
  const stream = new ReadableStream({ start(source) { source.close(); } });
  await c.pumpSSEStream(stream, controller, c.state.sessionEpoch);
  assert.deepEqual(requests, [['GET', '/api/session', 'a']]);
  assert.equal(c.state.generation, '');
  assert.ok(c.els.workspaceView.hidden);
  assert.equal(c.els.inputDmBody.value, '');
});

test('reconnecting the same membership keeps drafts, changing membership clears them', async () => {
  const c = await app();
  joined(c);
  c.editReply(dm(1));
  c.els.replyBody.value = 'reply';
  c.els.inputDmBody.value = 'compose';
  let member = 'me';
  c.fetch = async (url, req) => {
    if (JSON.parse(req.body).action === 'whoami') {
      return json({ consortium: 'alpha', member_id: member, alias: 'editor' });
    }
    return json({ items: [dm(1)] });
  };
  const snapshot = { ...c.state.snapshot, members: c.state.members };
  await c.handleSnapshot(snapshot, c.state.sessionEpoch);
  assert.equal(c.els.replyBody.value, 'reply');
  assert.equal(c.els.inputDmBody.value, 'compose');
  member = 'new';
  await c.handleSnapshot(snapshot, c.state.sessionEpoch);
  assert.equal(c.state.human.memberId, 'new');
  assert.equal(c.els.inputDmBody.value, '');
  assert.equal(c.els.replyBody.value, '');
});

test('the first stream can fail and be retried without a reload', async () => {
  const c = await app();
  let attempts = 0;
  c.fetch = async (url, req) => {
    if (req.method === 'POST') return json({ connected: true, generation: 'g' + ++attempts });
    assert.equal(req.headers['X-Viewer-Generation'], 'g' + attempts);
    if (req.method === 'DELETE') return json({ disconnected: true });
    return json({ error: 'bad connection' }, attempts === 1 ? 401 : 502);
  };
  for (let i = 1; i <= 2; i++) {
    c.els.inputKey.value = 'temporary-key';
    await c.connectWithPayload({ host: 'http://127.0.0.1:7477', key: c.els.inputKey.value });
    assert.equal(c.els.inputKey.value, '');
    assert.equal(attempts, i);
    assert.equal(c.state.connected, false);
    assert.equal(c.els.btnConnect.disabled, false);
    assert.match(c.els.connectError.textContent, /bad connection/);
  }
});

test('disconnect clears visible and hidden room data before waiting on HTTP', async () => {
  const c = await app();
  joined(c);
  c.editReply(dm(1));
  c.els.replyBody.value = 'private reply';
  c.els.inputDmBody.value = 'private draft';
  c.els.inputSearch.value = 'private search';
  c.els.timelineList.textContent = 'private history';
  c.els.inboxList.textContent = 'private inbox';
  let finish;
  c.fetch = () => new Promise(resolve => { finish = resolve; });
  const leaving = c.disconnectSession();
  assert.ok(c.els.workspaceView.hidden);
  for (const el of [c.els.inputDmBody, c.els.replyBody, c.els.inputSearch]) assert.equal(el.value, '');
  for (const el of [c.els.inboxList, c.els.timelineList]) assert.equal(el.textContent, '');
  finish(json({ disconnected: true }));
  await leaving;
  c.attachConnection({ connected: true, generation: 'b' });
  c.updateTopbar();
  assert.ok(c.els.workspaceView.hidden);
  const loading = c.handleSnapshot({ name: 'beta', through: 'end', connection: 'b', members: [] }, c.state.sessionEpoch);
  assert.equal(c.els.metaConsortium.textContent, 'beta');
  assert.equal(c.els.timelineList.textContent, '');
  finish(json({ items: [], next: null }));
  await loading;
});

test('inbox refresh keeps old pages and the first ACK, including a late response', async () => {
  const c = await app();
  joined(c);
  const h = c.state.human;
  h.inboxItems = Array.from({length: 55}, (_, i) => dm(i + 1));
  let finish;
  c.fetch = () => new Promise(resolve => { finish = resolve; });
  const loading = c.loadInbox(false);
  c.applyLiveEvent('message.acknowledged', { id: '50', acknowledged_at: 123 });
  c.applyLiveEvent('message.acknowledged', { id: '56', acknowledged_at: 124 });
  finish(json({ items: Array.from({length: 32}, (_, i) => dm(i + 25)) }));
  await loading;
  assert.equal(h.inboxItems.length, 56);
  assert.equal(h.inboxOldestId, '1');
  assert.equal(h.inboxItems[49].acknowledged_at, 123);
  assert.equal(h.inboxItems[55].acknowledged_at, 124);
});

test('a burst, even during older-page loading, does not leave a gap or duplicates', async () => {
  const c = await app();
  joined(c);
  const h = c.state.human;
  h.inboxItems = Array.from({length: 32}, (_, i) => dm(i + 32));
  h.inboxOldestId = '32';
  h.inboxHasOlder = true;
  const requests = [];
  c.fetch = async (_, req) => {
    const { through, latest } = JSON.parse(req.body);
    assert.equal(latest, true);
    requests.push(through);
    const end = Number(through || 140);
    return json({ items: Array.from({length: 32}, (_, i) => dm(end - 31 + i)) });
  };
  const loading = c.loadInbox(true);
  c.applyLiveEvent('message.created', { ...dm(140), to_id: 'me' });
  await loading;
  await tick();
  assert.deepEqual(requests, ['32', undefined, '109', '78']);
  assert.deepEqual(Array.from(h.inboxItems, x => x.id), Array.from({length: 140}, (_, i) => String(i + 1)));
  assert.equal(h.inboxLoading, false);
});

test('a reply draft survives live changes, target switches and failed writes', async () => {
  const c = await app();
  joined(c);
  c.editReply(dm(1));
  c.els.replyBody.value = 'draft one';
  c.applyLiveEvent('observers.changed', { observer_count: 2 });
  c.applyLiveEvent('message.acknowledged', { id: '1', acknowledged_at: 123 });
  assert.equal(c.els.replyBody.value, 'draft one');
  c.editReply(dm(2));
  assert.equal(c.els.replyBody.value, '');
  c.els.replyBody.value = 'draft two';
  c.editReply(dm(1));
  assert.equal(c.els.replyBody.value, 'draft one');
  let attempts = 0;
  c.fetch = async () => {
    attempts++;
    return { ok: true, status: 200, text: async () => { throw Error('connection closed'); } };
  };
  await c.sendHumanReply('1', c.els.replyBody.value);
  assert.equal(attempts, 1);
  assert.match(c.els.humanAlert.textContent, /uncertain/);
  assert.equal(c.els.replyBody.value, 'draft one');
  c.applyLiveEvent('member.left', { id: 'left', member_id: 'me', alias: 'editor' });
  assert.equal(c.state.human.replyDrafts.size, 0);
  assert.equal(c.els.replyBody.value, '');
});

test('only a complete send success clears the submitted draft', async () => {
  const c = await app();
  joined(c);
  c.els.inputDmBody.value = 'first';
  for (const response of [new Response('{'), json({}), json({ id: 'not-a-uuid' }), json(null)]) {
    c.fetch = async () => response;
    await c.els.composeForm.fire('submit');
    assert.match(c.els.humanAlert.textContent, /uncertain/);
    assert.equal(c.els.inputDmBody.value, 'first');
  }
  c.fetch = async () => json({ error: 'recipient changed' }, 400);
  await c.els.composeForm.fire('submit');
  assert.match(c.els.humanAlert.textContent, /rejected/);
  assert.equal(c.els.inputDmBody.value, 'first');
  let finish;
  c.fetch = () => new Promise(resolve => { finish = resolve; });
  const sending = c.els.composeForm.fire('submit');
  c.els.inputDmBody.value = 'second';
  c.els.inputDmBody.fire('input');
  finish(json(sent));
  await sending;
  assert.equal(c.els.inputDmBody.value, 'second');
  c.fetch = async () => json(sent);
  await c.els.composeForm.fire('submit');
  assert.equal(c.els.inputDmBody.value, '');
});

test('version notices track only the live host, even while history is loading', async () => {
  const requests = [];
  const c = await app(req => {
    requests.push([req.credentials, req.body, Object.keys(req.headers)]);
    return json({
      version: 'v0.9.4', automatic: true,
      releases: { viewer: { tag: 'v0.10.0' }, host: { tag: 'v1.1.0' } },
    });
  });
  const el = c.document.getElementById;
  assert.equal(el('update-count').textContent, '1');
  assert.match(el('viewer-status').textContent, /v0\.10\.0 available/);
  assert.equal(el('viewer-release').href, 'https://github.com/the-fabri/consortium-viewer/releases/tag/v0.10.0');
  joined(c);
  assert.equal(el('host-version').textContent, 'Version not shared');
  c.state.loadingHistory = true;
  let writer;
  const stream = new ReadableStream({ start(s) { writer = s; } });
  const pumping = c.pumpSSEStream(stream, new AbortController(), c.state.sessionEpoch);
  async function version(data) {
    writer.enqueue(new TextEncoder().encode('event: server.version\ndata: ' + JSON.stringify(data) + '\n\n'));
    await tick();
  }
  await version({ server_version: '1.0.12' });
  assert.equal(el('update-count').textContent, '2');
  assert.equal(el('host-version').textContent, 'v1.0.12');
  assert.equal(el('host-release').href, 'https://github.com/the-fabri/consortium/releases/tag/v1.1.0');
  await version({});
  assert.equal(el('update-count').textContent, '1');
  assert.ok(el('host-release').hidden);
  assert.equal(el('host-release').href, undefined);
  assert.equal(el('host-version').textContent, 'Version not shared');
  await version({ server_version: '1.0.0/../../untrusted' });
  assert.equal(el('host-version').textContent, 'Version not shared');
  await version({ server_version: '1.1.0' });
  assert.equal(el('host-status').textContent, 'No newer release');
  assert.equal(c.state.bufferedEvents.length, 0);
  writer.close();
  await pumping;
  c.clearConnection();
  assert.equal(el('host-version').textContent, 'Connect to a host');
  assert.deepEqual(requests, ['status', 'auto'].map(action => ['omit', JSON.stringify({ action }), ['Content-Type']]));
});

test('manual checks work with automatic checks off and never mistake failure for current', async () => {
  const actions = [];
  const c = await app(req => {
    const request = JSON.parse(req.body);
    actions.push(request);
    return json({ version: '0.10.4', automatic: request.automatic || false, releases: { viewer: {}, host: {} } });
  });
  const el = c.document.getElementById;
  assert.equal(el('viewer-version').textContent, 'v0.10.4');
  assert.equal(el('viewer-status').textContent, 'Not checked');
  await el('check-updates').fire('click');
  assert.equal(el('viewer-status').textContent, 'Unavailable');
  assert.ok(el('update-count').hidden);
  el('auto-updates').checked = true;
  await el('auto-updates').fire('change');
  assert.deepEqual(actions, [
    { action: 'status' }, { action: 'manual' }, { action: 'configure', automatic: true }, { action: 'auto' },
  ]);
});

test('a late update check cannot restore the version of a previous host', async () => {
  let finish;
  const c = await app(() => new Promise(resolve => { finish = resolve; }));
  joined(c);
  await c.handleSnapshot({ name: 'alpha', server_version: '0.1.0', members: [] }, c.state.sessionEpoch);
  const el = c.document.getElementById;
  assert.equal(el('host-version').textContent, 'v0.1.0');
  c.clearConnection();
  joined(c);
  finish(json({ version: 'devel', releases: { viewer: { tag: 'v0.2.0' }, host: { tag: 'v0.3.0' } } }));
  await tick();
  assert.equal(el('viewer-version').textContent, 'Development build');
  assert.equal(el('host-version').textContent, 'Version not shared');
  assert.ok(el('update-count').hidden);
});

function ipc() {
  const context = vm.createContext({ TextDecoder, ReadableStream });
  vm.runInContext(readFileSync(join(__dirname, 'desktop/transport.js'), 'utf8'), context);
  const stream = {
    OPEN: 1, readyState: 1,
    send(value) { this.sent = value; },
    push(value) { this.onmessage({ data: new TextEncoder().encode(value).buffer }); },
    close() { this.readyState = 3; this.onclose(); },
  };
  const transport = context.desktopTransport(() => ({
    Stream(name) { assert.equal(name, 'observe'); return stream; },
  }));
  return { transport, stream };
}

test('IPC reports stream rejections before the UI starts consuming frames', async () => {
  const { transport, stream } = ipc();
  const opened = transport.observe('first', new AbortController().signal);
  await tick();
  stream.onopen();
  assert.equal(stream.sent, '"first"');
  stream.push(JSON.stringify({ status: 401, body: { error: 'expired' } }));
  const reply = await opened;
  assert.equal(reply.status, 401);
  assert.equal(reply.body.error, 'expired');
  assert.equal(stream.readyState, 3);
});

test('IPC preserves an immediate snapshot and closes the stream on disconnect', async () => {
  const { transport, stream } = ipc();
  const controller = new AbortController();
  const opened = transport.observe('second', controller.signal);
  await tick();
  stream.onopen();
  stream.push('{"status":200}');
  const frame = 'event: snapshot\ndata: {"name":"연합체"}\n\n';
  stream.push(frame);
  const reader = (await opened).body.getReader();
  assert.equal(new TextDecoder().decode((await reader.read()).value), frame);
  controller.abort();
  assert.equal((await reader.read()).done, true);
  assert.equal(stream.readyState, 3);
});

test('closing a window during an IPC handshake never waits for the host', async () => {
  const { transport, stream } = ipc();
  const controller = new AbortController();
  const pending = transport.observe('third', controller.signal);
  await tick();
  controller.abort();
  await assert.rejects(pending, /cancelled/);
  assert.equal(stream.readyState, 3);
});
