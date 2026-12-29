// Consortium Viewer frontend
// Security and protocol invariants:
// - Never store connection keys in URLs, localStorage, or sessionStorage.
// - Never render untrusted peer text via innerHTML; always use textContent / createTextNode.
// - Reading messages in the Observation Timeline never sends an ACK.
// - Never auto-retry send or reply on uncertain failure.
// - Epoch guards and AbortControllers prevent stale history/inbox responses from mixing across sessions or snapshots.

const MAX_HISTORY_PAGES_PER_BATCH = 100;
const INBOX_PAGE_LIMIT = 32;

const state = {
  connected: false,
  connecting: false,
  generation: '', // Bound to one connection, independent of the transport.
  host: '',

  // Monotonic generation counters to prevent stale async responses mixing across sessions/snapshots/memberships.
  sessionEpoch: 0,
  snapshotEpoch: 0,
  inboxEpoch: 0,

  // Observation state
  streamAbort: null,
  historyAbort: null,
  inboxAbort: null,
  streamStatus: 'Disconnected',
  snapshot: null,
  members: [], // current active members (with factual pending_dms / sending_dms counts)
  historyItems: [], // chronological items up to snapshot.through
  liveItems: [], // chronological live SSE items received after snapshot
  timelineById: new Map(),
  aliasMemberIds: new Map(), // alias -> Set(member_id) seen in members or timeline
  loadingHistory: false,
  historyConnection: '',
  historyThrough: null,
  historyNext: null,
  historyIncomplete: false,
  historyIncompleteReason: '',
  bufferedEvents: [],

  // Filters
  filterKind: 'all', // 'all' | 'dm' | 'events'
  searchQuery: '',
  filterMemberId: '',
  filterMemberLabel: '',

  // Human participation state
  human: {
    membershipKnown: false,
    membershipError: '',
    alias: null,
    memberId: null,
    consortium: null,
    activeTab: 'inbox', // 'inbox' | 'compose'
    selectedRecipientId: '',
    selectedRecipientAlias: '',
    recipientNotice: '',
    inboxItems: [], // ParticipantInboxItem[] in chronological order (oldest -> newest)
    inboxOldestId: null,
    inboxHasOlder: false,
    inboxLoading: false,
    refreshPending: false,
    receipts: new Map(),
    openedBodies: new Map(), // dm id -> full body string
    replyTargetId: null,
    replyDrafts: new Map(),
    busyWrite: false,
    composeRevision: 0,
  },
};

const els = {
  sessionSummary: document.getElementById('session-summary'),
  metaConsortium: document.getElementById('meta-consortium'),
  metaMode: document.getElementById('meta-mode'),
  metaObservers: document.getElementById('meta-observers'),
  metaStream: document.getElementById('meta-stream'),
  topbarActions: document.getElementById('topbar-actions'),
  btnReconnect: document.getElementById('btn-reconnect'),
  btnDisconnect: document.getElementById('btn-disconnect'),

  connectView: document.getElementById('connect-view'),
  connectForm: document.getElementById('connect-form'),
  inputHost: document.getElementById('input-host'),
  inputKey: document.getElementById('input-key'),
  connectError: document.getElementById('connect-error'),
  btnConnect: document.getElementById('btn-connect'),

  mobileTabs: document.getElementById('mobile-tabs'),
  workspaceView: document.getElementById('workspace-view'),

  memberCount: document.getElementById('member-count'),
  memberList: document.getElementById('member-list'),
  inputSearch: document.getElementById('input-search'),
  activeMemberFilter: document.getElementById('active-member-filter'),
  activeMemberFilterLabel: document.getElementById('active-member-filter-label'),
  btnClearMemberFilter: document.getElementById('btn-clear-member-filter'),

  timelineCount: document.getElementById('timeline-count'),
  streamBanner: document.getElementById('stream-banner'),
  historyBanner: document.getElementById('history-banner'),
  historyBannerText: document.getElementById('history-banner-text'),
  btnLoadMoreHistory: document.getElementById('btn-load-more-history'),
  timelineScroll: document.getElementById('timeline-scroll'),
  timelineEmpty: document.getElementById('timeline-empty'),
  timelineList: document.getElementById('timeline-list'),
  btnJumpLatest: document.getElementById('btn-jump-latest'),

  participationStatus: document.getElementById('participation-status'),
  humanObserveOnly: document.getElementById('human-observe-only'),
  humanJoinSection: document.getElementById('human-join-section'),
  joinForm: document.getElementById('join-form'),
  inputAlias: document.getElementById('input-alias'),
  joinError: document.getElementById('join-error'),
  btnJoin: document.getElementById('btn-join'),

  humanActiveSection: document.getElementById('human-active-section'),
  humanAliasDisplay: document.getElementById('human-alias-display'),
  humanIdDisplay: document.getElementById('human-id-display'),
  btnLeave: document.getElementById('btn-leave'),
  humanAlert: document.getElementById('human-alert'),
  humanInboxPanel: document.getElementById('human-inbox-panel'),
  humanComposePanel: document.getElementById('human-compose-panel'),
  btnRefreshInbox: document.getElementById('btn-refresh-inbox'),
  inboxEmpty: document.getElementById('inbox-empty'),
  inboxList: document.getElementById('inbox-list'),
  btnInboxMore: document.getElementById('btn-inbox-more'),
  replyForm: document.getElementById('reply-form'),
  replyLabel: document.getElementById('reply-label'),
  replyBody: document.getElementById('reply-body'),
  btnCancelReply: document.getElementById('btn-cancel-reply'),
  btnSendReply: document.getElementById('btn-send-reply'),

  composeForm: document.getElementById('compose-form'),
  selectRecipient: document.getElementById('select-recipient'),
  recipientNotice: document.getElementById('recipient-notice'),
  inputDmBody: document.getElementById('input-dm-body'),
  composeStatus: document.getElementById('compose-status'),
  btnSendDm: document.getElementById('btn-send-dm'),
};

function shortId(id) {
  if (!id || typeof id !== 'string') return '';
  return id.slice(0, 8);
}

function formatTime(unixSeconds) {
  if (!unixSeconds || typeof unixSeconds !== 'number') return '';
  const d = new Date(unixSeconds * 1000);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

function formatDateTime(unixSeconds) {
  if (!unixSeconds || typeof unixSeconds !== 'number') return '';
  const d = new Date(unixSeconds * 1000);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

function recordAliasIdentity(alias, memberId) {
  if (!alias || !memberId) return;
  let set = state.aliasMemberIds.get(alias);
  if (!set) {
    set = new Set();
    state.aliasMemberIds.set(alias, set);
  }
  set.add(memberId);
}

function aliasHasMultipleIds(alias) {
  const set = state.aliasMemberIds.get(alias);
  return Boolean(set && set.size > 1);
}

function abortController(refName) {
  if (state[refName]) {
    state[refName].abort();
    state[refName] = null;
  }
}

const CONNECTION_CHANGED = 'Connection changed in another tab. Reload to use the current connection.';
const MESSAGE_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

function uncertainOutcome(message) {
  return Object.assign(new Error(message), { uncertain: true });
}

async function apiJSON(action, options = {}) {
  const epoch = state.sessionEpoch;
  let resp;
  try {
    resp = await viewerTransport.request(action, options.generation ?? state.generation, options.body, options.signal);
  } catch {
    if (options.signal?.aborted) {
      throw Object.assign(new Error('Request cancelled'), { aborted: true });
    }
    throw uncertainOutcome('Could not confirm the viewer response.');
  }

  if (resp.status === 409) {
    if (epoch === state.sessionEpoch) clearConnection(CONNECTION_CHANGED);
    throw new Error(CONNECTION_CHANGED);
  }
  const data = resp.body;
  if (resp.status < 200 || resp.status >= 300) {
    const msg = data?.error || data?.message || `Request failed (${resp.status})`;
    throw Object.assign(new Error(msg), { status: resp.status, uncertain: resp.status >= 500 });
  }
  if (['send', 'reply'].includes(options.body?.action) &&
      (typeof data?.id !== 'string' || !MESSAGE_ID.test(data.id))) {
    throw uncertainOutcome('Missing or invalid message UUID.');
  }
  return data;
}

function showError(el, message) {
  if (!message) {
    el.textContent = '';
    el.classList.add('hidden');
    return;
  }
  el.textContent = message;
  el.classList.remove('hidden');
}

function setStreamBanner(message) {
  if (!message) {
    els.streamBanner.textContent = '';
    els.streamBanner.classList.add('hidden');
    return;
  }
  els.streamBanner.textContent = message;
  els.streamBanner.classList.remove('hidden');
}

function updateHistoryBanner() {
  if (!state.historyIncomplete) {
    els.historyBanner.classList.add('hidden');
    els.historyBannerText.textContent = '';
    return;
  }
  els.historyBannerText.textContent =
    state.historyIncompleteReason || 'Additional history items remain before the current snapshot.';
  els.btnLoadMoreHistory.disabled = state.loadingHistory;
  els.btnLoadMoreHistory.textContent = state.loadingHistory ? 'Loading history...' : 'Load remaining history';
  els.historyBanner.classList.remove('hidden');
}

function resetObservationState() {
  state.snapshotEpoch += 1;
  abortController('historyAbort');
  state.snapshot = null;
  state.members = [];
  state.historyItems = [];
  state.liveItems = [];
  state.timelineById = new Map();
  state.aliasMemberIds = new Map();
  state.loadingHistory = false;
  state.historyConnection = '';
  state.historyThrough = null;
  state.historyNext = null;
  state.historyIncomplete = false;
  state.historyIncompleteReason = '';
  state.bufferedEvents = [];
  state.filterMemberId = '';
  state.filterMemberLabel = '';
  updateHistoryBanner();
}

function resetHumanState() {
  state.inboxEpoch += 1;
  abortController('inboxAbort');
  state.human.membershipKnown = false;
  state.human.membershipError = '';
  state.human.activeTab = 'inbox';
  state.human.alias = null;
  state.human.memberId = null;
  state.human.consortium = null;
  state.human.selectedRecipientId = '';
  state.human.selectedRecipientAlias = '';
  state.human.recipientNotice = '';
  state.human.inboxItems = [];
  state.human.inboxOldestId = null;
  state.human.inboxHasOlder = false;
  state.human.inboxLoading = false;
  state.human.openedBodies = new Map();
  state.human.replyTargetId = null;
  state.human.replyDrafts.clear();
  state.human.receipts.clear();
  state.human.refreshPending = false;
  state.human.busyWrite = false;
  els.inboxList.textContent = '';
  els.inputAlias.value = '';
  els.selectRecipient.textContent = '';
  els.inputDmBody.value = '';
  els.humanAliasDisplay.textContent = '';
  els.humanIdDisplay.textContent = '';
  els.humanIdDisplay.title = '';
  els.replyLabel.textContent = '';
  els.replyBody.value = '';
  els.replyForm.classList.add('hidden');
  els.btnJoin.disabled = false;
  els.btnLeave.disabled = false;
  els.btnSendDm.disabled = true;
  els.humanActiveSection.classList.add('hidden');
  els.humanJoinSection.classList.add('hidden');
  showError(els.participationStatus, '');
  showError(els.humanAlert, '');
  showError(els.joinError, '');
  showError(els.composeStatus, '');
  showError(els.recipientNotice, '');
}

const updates = createUpdatePanel(viewerTransport);

function updateTopbar() {
  updates.setHost(state.connected && state.streamStatus === 'Connected'
    ? state.snapshot?.server_version ?? '' : null);
  if (!state.connected) {
    els.sessionSummary.classList.add('hidden');
    els.topbarActions.classList.add('hidden');
    els.mobileTabs.classList.add('hidden');
    els.workspaceView.classList.add('hidden');
    els.connectView.classList.remove('hidden');
    return;
  }

  els.connectView.classList.add('hidden');
  els.sessionSummary.classList.remove('hidden');
  els.topbarActions.classList.remove('hidden');
  els.mobileTabs.classList.toggle('hidden', !state.snapshot);
  els.workspaceView.classList.toggle('hidden', !state.snapshot);

  els.metaConsortium.textContent = state.snapshot ? state.snapshot.name : state.host;
  if (state.snapshot) {
    els.metaMode.textContent = state.snapshot.can_participate ? 'Observe & participate' : 'Observe only';
    els.metaObservers.textContent = `Observers: ${state.snapshot.observer_count}`;
  } else {
    els.metaMode.textContent = 'Connecting';
    els.metaObservers.textContent = 'Observers: -';
  }
  els.metaStream.textContent = state.streamStatus;
  els.btnReconnect.classList.toggle('hidden',
    state.streamStatus !== 'Disconnected' && !state.human.membershipError);
}

function closeEventSource() {
  abortController('streamAbort');
}

async function startObserveStream(isInitialConnect = false) {
  closeEventSource();
  setStreamBanner('');
  state.streamStatus = 'Connecting';
  state.human.membershipKnown = false;
  state.human.membershipError = '';
  renderHumanPane();
  updateTopbar();

  const capturedSessionEpoch = state.sessionEpoch;
  const controller = new AbortController();
  state.streamAbort = controller;

  let resp;
  try {
    resp = await viewerTransport.observe(state.generation, controller.signal);
  } catch {
    if (controller.signal.aborted || capturedSessionEpoch !== state.sessionEpoch) return false;
    state.streamStatus = 'Disconnected';
    if (isInitialConnect) {
      await disconnectSession('Could not start observation.');
      return false;
    }
    updateTopbar();
    setStreamBanner('Observation stream lost. Use Reconnect to open a fresh stream and snapshot.');
    return false;
  }

  if (controller.signal.aborted || capturedSessionEpoch !== state.sessionEpoch) {
    controller.abort();
    return false;
  }

  if (resp.status !== 200) {
    let message = resp.body?.error || `Stream rejected (${resp.status})`;
    if (controller.signal.aborted || capturedSessionEpoch !== state.sessionEpoch) return false;
    if (resp.status === 409) {
      clearConnection(CONNECTION_CHANGED);
      return false;
    }
    if (resp.status === 401) {
      message = `Unauthorized (401): ${message}`;
    }

    state.streamStatus = 'Disconnected';
    if (isInitialConnect) {
      await disconnectSession(message);
      return false;
    }
    updateTopbar();
    setStreamBanner(`${message}. Use Reconnect or Disconnect to enter a new key.`);
    return false;
  }

  if (!resp.body) {
    if (isInitialConnect) {
      await disconnectSession('Streaming is unavailable.');
      return false;
    }
    state.streamStatus = 'Disconnected';
    updateTopbar();
    return false;
  }

  pumpSSEStream(resp.body, controller, capturedSessionEpoch).catch(() => {});
  return true;
}

async function pumpSSEStream(readableBody, controller, capturedSessionEpoch) {
  const reader = readableBody.getReader();
  const decoder = new TextDecoder('utf-8');
  let buffer = '';
  let eventName = 'message';
  let dataLines = [];

  const dispatchFrame = () => {
    if (capturedSessionEpoch !== state.sessionEpoch) return;
    if (dataLines.length === 0) {
      eventName = 'message';
      return;
    }
    const rawData = dataLines.join('\n');
    const name = eventName || 'message';
    eventName = 'message';
    dataLines = [];

    let payload;
    try {
      payload = JSON.parse(rawData);
    } catch {
      return;
    }

    if (name === 'snapshot') {
      handleSnapshot(payload, capturedSessionEpoch);
    } else if (name === 'server.version') {
      // This describes the current connection. Clear a hidden version even
      // while historical messages are still loading.
      if (state.snapshot) {
        state.snapshot.server_version = payload?.server_version;
        updateTopbar();
      }
    } else if (state.loadingHistory) {
      state.bufferedEvents.push({ eventName: name, payload });
    } else {
      applyLiveEvent(name, payload);
    }
  };

  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (controller.signal.aborted || capturedSessionEpoch !== state.sessionEpoch) break;
      buffer += decoder.decode(value, { stream: true });

      let newlineIdx;
      while ((newlineIdx = buffer.indexOf('\n')) !== -1) {
        let line = buffer.slice(0, newlineIdx);
        buffer = buffer.slice(newlineIdx + 1);
        if (line.endsWith('\r')) {
          line = line.slice(0, -1);
        }

        if (line === '') {
          dispatchFrame();
        } else if (line.startsWith(':')) {
          // SSE keepalive comment
        } else if (line.startsWith('event:')) {
          eventName = line.slice(6).trim();
        } else if (line.startsWith('data:')) {
          let val = line.slice(5);
          if (val.startsWith(' ')) val = val.slice(1);
          dataLines.push(val);
        }
      }
    }
  } catch {
    if (controller.signal.aborted) return;
  } finally {
    try {
      reader.releaseLock();
    } catch {
      // ignore
    }
  }

  if (
    !controller.signal.aborted &&
    capturedSessionEpoch === state.sessionEpoch &&
    state.connected &&
    state.streamAbort === controller
  ) {
    state.streamAbort = null;
    state.streamStatus = 'Disconnected';
    updateTopbar();
    renderHumanPane();
    setStreamBanner('Observation stream closed. Use Reconnect to open a fresh stream and snapshot.');
    // Replacing a cookie in a sibling tab also closes our stream. Never
    // silently attach the old UI (or its drafts) to the new connection.
    try {
      const current = await apiJSON('Status');
      if (capturedSessionEpoch === state.sessionEpoch && current.generation !== state.generation) {
        clearConnection(CONNECTION_CHANGED);
      }
    } catch {
      // A temporary outage is recoverable via Reconnect with our generation.
    }
  }
}

async function handleSnapshot(snap, capturedSessionEpoch) {
  if (capturedSessionEpoch !== state.sessionEpoch) return;

  if (state.snapshot && state.snapshot.name !== snap.name) {
    clearConnection(CONNECTION_CHANGED);
    return;
  }
  resetObservationState();
  abortController('inboxAbort');
  state.human.inboxLoading = false;
  state.human.refreshPending = false;
  state.human.membershipKnown = false;
  state.human.membershipError = '';
  if (!snap.can_participate) {
    resetHumanState();
  }

  const capturedSnapshotEpoch = state.snapshotEpoch;
  state.snapshot = snap;
  state.streamStatus = 'Connected';
  state.members = Array.isArray(snap.members)
    ? snap.members.map((m) => ({
        ...m,
        pending_dms: typeof m.pending_dms === 'number' ? m.pending_dms : 0,
        sending_dms: typeof m.sending_dms === 'number' ? m.sending_dms : 0,
      }))
    : [];
  for (const m of state.members) {
    recordAliasIdentity(m.alias, m.id);
  }
  state.historyConnection = snap.connection || '';
  state.historyThrough = snap.through || null;
  state.historyNext = null;
  state.historyIncomplete = false;
  state.historyIncompleteReason = '';
  state.bufferedEvents = [];

  setStreamBanner('');
  updateHistoryBanner();
  updateTopbar();
  renderMembers();
  renderHumanPane();

  // Render an empty timeline before the first history response. Membership
  // recovery is independent of the number of retained history pages.
  renderTimeline(false);
  const jobs = [fetchHistoryPages(capturedSessionEpoch, capturedSnapshotEpoch, true)];
  if (snap.can_participate) jobs.push(refreshWhoamiAndInbox(capturedSessionEpoch, capturedSnapshotEpoch));
  await Promise.all(jobs);
}

function drainBufferedEvents(capturedSessionEpoch, capturedSnapshotEpoch) {
  let hadNewTimelineItems = false;
  while (state.bufferedEvents.length > 0) {
    if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
      return { hadNewTimelineItems: false };
    }
    const item = state.bufferedEvents.shift();
    if (item.eventName === 'message.created' || item.eventName.startsWith('member.')) {
      hadNewTimelineItems = true;
    }
    applyLiveEvent(item.eventName, item.payload, { silentRender: true });
  }
  return { hadNewTimelineItems };
}

async function fetchHistoryPages(capturedSessionEpoch, capturedSnapshotEpoch, isInitial) {
  if (!state.historyThrough || !state.historyConnection) {
    state.historyIncomplete = false;
    state.historyIncompleteReason = '';
    drainBufferedEvents(capturedSessionEpoch, capturedSnapshotEpoch);
    updateTopbar();
    renderMembers();
    renderTimeline(isInitial);
    renderHumanPane();
    updateHistoryBanner();
    return;
  }

  const wasNearBottom = isNearBottom(els.timelineScroll);
  abortController('historyAbort');
  const controller = new AbortController();
  state.historyAbort = controller;
  state.loadingHistory = true;
  updateHistoryBanner();

  let after = isInitial ? '' : (state.historyNext || '');

  try {
    for (let page = 0; page < MAX_HISTORY_PAGES_PER_BATCH; page++) {
      if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
        return;
      }
      const body = {
        connection: state.historyConnection,
        limit: 32,
        through: state.historyThrough,
        ...(after ? { after } : {}),
      };
      const res = await apiJSON('History', {
        body,
        signal: controller.signal,
      });

      if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
        return;
      }

      const items = Array.isArray(res.items) ? res.items : [];
      for (const item of items) {
        upsertTimelineItem(item, 'history');
      }

      if (!res.next) {
        state.historyNext = null;
        state.historyIncomplete = false;
        state.historyIncompleteReason = '';
        return;
      }
      after = res.next;
      state.historyNext = res.next;
    }

    // Batch page cap reached while next cursor is still non-null.
    state.historyIncomplete = true;
    state.historyIncompleteReason = `Loaded ${state.historyItems.length} historical items; more history remains before this snapshot.`;
  } catch (err) {
    if (err && err.aborted) return;
    if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
      return;
    }
    state.historyNext = after || null;
    state.historyIncomplete = true;
    state.historyIncompleteReason = `History loading stopped early (${err.message}). Some older items may be missing.`;
  } finally {
    if (state.historyAbort === controller) {
      state.historyAbort = null;
    }
    if (capturedSessionEpoch === state.sessionEpoch && capturedSnapshotEpoch === state.snapshotEpoch) {
      state.loadingHistory = false;
      const drained = drainBufferedEvents(capturedSessionEpoch, capturedSnapshotEpoch);
      updateTopbar();
      renderMembers();
      renderTimeline(isInitial || wasNearBottom);
      renderHumanPane();
      updateHistoryBanner();
      if (!isInitial && !wasNearBottom && drained.hadNewTimelineItems) {
        els.btnJumpLatest.classList.remove('hidden');
      }
    }
  }
}

function upsertTimelineItem(item, source) {
  if (!item || !item.id) return false;
  if (item.kind === 'dm') {
    recordAliasIdentity(item.from, item.from_id);
    recordAliasIdentity(item.to, item.to_id);
  } else if (item.member_id) {
    recordAliasIdentity(item.alias, item.member_id);
    if (item.previous_alias) {
      recordAliasIdentity(item.previous_alias, item.member_id);
    }
  }

  if (state.timelineById.has(item.id)) {
    const existing = state.timelineById.get(item.id);
    Object.assign(existing, item);
    return false;
  }
  state.timelineById.set(item.id, item);
  if (source === 'history') {
    state.historyItems.push(item);
  } else {
    state.liveItems.push(item);
  }
  return true;
}

function allTimelineItems() {
  if (state.liveItems.length === 0) return state.historyItems;
  if (state.historyItems.length === 0) return state.liveItems;
  return state.historyItems.concat(state.liveItems);
}

function adjustMemberQueueCount(memberId, dmState, delta) {
  if (!memberId || !dmState) return;
  const member = state.members.find((m) => m.id === memberId);
  if (!member) return;
  if (dmState === 'pending') {
    member.pending_dms = Math.max(0, (member.pending_dms || 0) + delta);
  } else if (dmState === 'sending') {
    member.sending_dms = Math.max(0, (member.sending_dms || 0) + delta);
  }
}

function isNearBottom(el) {
  return el.scrollHeight - el.scrollTop - el.clientHeight < 72;
}

function applyLiveEvent(eventName, payload, opts = {}) {
  const wasNearBottom = isNearBottom(els.timelineScroll);

  switch (eventName) {
    case 'message.created': {
      const isNew = upsertTimelineItem(payload, 'live');
      if (isNew && payload.kind === 'dm') {
        adjustMemberQueueCount(payload.to_id, payload.state, +1);
      }
      if (state.human.memberId && payload.to_id === state.human.memberId) {
        loadInbox(false).catch(() => {});
      }
      break;
    }

    case 'message.delivery_changed': {
      const dm = state.timelineById.get(payload.id);
      const hasExplicitTransition =
        typeof payload.to_id === 'string' &&
        payload.to_id !== '' &&
        typeof payload.previous_state === 'string' &&
        payload.previous_state !== '';

      if (hasExplicitTransition) {
        if (payload.previous_state !== payload.state) {
          adjustMemberQueueCount(payload.to_id, payload.previous_state, -1);
          adjustMemberQueueCount(payload.to_id, payload.state, +1);
        }
      } else if (dm && dm.state !== payload.state) {
        // Backward-compatible fallback when older payloads omit to_id/previous_state.
        adjustMemberQueueCount(dm.to_id, dm.state, -1);
        adjustMemberQueueCount(dm.to_id, payload.state, +1);
      }

      if (dm) {
        dm.state = payload.state;
      }
      const inboxItem = state.human.inboxItems.find((x) => x.id === payload.id);
      if (inboxItem) {
        inboxItem.state = payload.state;
      }
      break;
    }

    case 'message.acknowledged': {
      const dm = state.timelineById.get(payload.id);
      if (dm && !dm.acknowledged_at) {
        dm.acknowledged_at = payload.acknowledged_at;
      }
      if (state.human.memberId) rememberReceipt(payload.id, payload.acknowledged_at);
      break;
    }

    case 'member.joined': {
      upsertTimelineItem(payload, 'live');
      const exists = state.members.some((m) => m.id === payload.member_id);
      if (!exists && payload.member_id) {
        state.members.push({
          id: payload.member_id,
          alias: payload.alias,
          harness: payload.harness || '',
          kind: payload.member_kind || 'agent',
          delivery: payload.delivery || '',
          pending_dms: 0,
          sending_dms: 0,
        });
      }
      break;
    }

    case 'member.left': {
      upsertTimelineItem(payload, 'live');
      state.members = state.members.filter((m) => m.id !== payload.member_id);
      if (state.human.selectedRecipientId && payload.member_id === state.human.selectedRecipientId) {
        const leftAlias = state.human.selectedRecipientAlias || payload.alias || 'recipient';
        state.human.selectedRecipientId = '';
        state.human.selectedRecipientAlias = '';
        state.human.recipientNotice = `Selected recipient @${leftAlias} (#${shortId(payload.member_id)}) left the consortium. Explicitly select a recipient before sending.`;
      }
      if (state.human.memberId && payload.member_id === state.human.memberId) {
        resetHumanState();
        state.human.membershipKnown = true;
      }
      break;
    }

    case 'member.renamed': {
      upsertTimelineItem(payload, 'live');
      const member = state.members.find((m) => m.id === payload.member_id);
      if (member) {
        member.alias = payload.alias;
      }
      if (state.human.selectedRecipientId && payload.member_id === state.human.selectedRecipientId) {
        const prevAlias = state.human.selectedRecipientAlias || payload.previous_alias || 'unknown';
        state.human.selectedRecipientId = '';
        state.human.selectedRecipientAlias = '';
        state.human.recipientNotice = `Selected recipient #${shortId(payload.member_id)} renamed from @${prevAlias} to @${payload.alias}. Explicitly re-select the recipient to confirm before sending.`;
      }
      if (state.human.memberId && payload.member_id === state.human.memberId) {
        state.human.alias = payload.alias;
      }
      break;
    }

    case 'observers.changed': {
      if (state.snapshot && typeof payload.observer_count === 'number') {
        state.snapshot.observer_count = payload.observer_count;
      }
      if (!opts.silentRender) updateTopbar();
      return;
    }
  }

  if (opts.silentRender) return;

  updateTopbar();
  renderMembers();
  renderTimeline(wasNearBottom);
  renderHumanPane();

  if (!wasNearBottom && (eventName === 'message.created' || eventName.startsWith('member.'))) {
    els.btnJumpLatest.classList.remove('hidden');
  }
}

function renderMembers() {
  els.memberCount.textContent = String(state.members.length);
  els.memberList.textContent = '';

  const sorted = [...state.members].sort((a, b) => a.alias.localeCompare(b.alias));
  for (const m of sorted) {
    const li = document.createElement('li');
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'member-item-btn';
    if (state.filterMemberId === m.id) {
      btn.classList.add('is-selected');
    }
    btn.title = `Filter timeline by @${m.alias} (${m.id})`;
    btn.addEventListener('click', () => {
      if (state.filterMemberId === m.id) {
        state.filterMemberId = '';
        state.filterMemberLabel = '';
      } else {
        state.filterMemberId = m.id;
        state.filterMemberLabel = `@${m.alias} (${shortId(m.id)})`;
      }
      renderMembers();
      renderTimeline(false);
    });

    const top = document.createElement('div');
    top.className = 'member-row-top';

    const aliasEl = document.createElement('span');
    aliasEl.className = 'member-alias';
    aliasEl.textContent = `@${m.alias}`;
    if (state.human.memberId && m.id === state.human.memberId) {
      aliasEl.textContent = `@${m.alias} (you)`;
    }

    const idEl = document.createElement('span');
    idEl.className = 'member-id-short';
    idEl.textContent = shortId(m.id);

    top.append(aliasEl, idEl);

    const meta = document.createElement('div');
    meta.className = 'member-meta-line';
    const kindSpan = document.createElement('span');
    kindSpan.textContent = m.kind || 'agent';
    if (m.kind === 'human') {
      kindSpan.className = 'member-human-mark';
    }
    meta.append(kindSpan, document.createTextNode(` · ${m.harness || 'unknown'} · ${m.delivery || 'unknown'}`));

    btn.append(top, meta);

    const pendingCount = typeof m.pending_dms === 'number' ? m.pending_dms : 0;
    const sendingCount = typeof m.sending_dms === 'number' ? m.sending_dms : 0;
    if (pendingCount > 0 || sendingCount > 0) {
      const queueParts = [];
      if (pendingCount > 0) queueParts.push(`${pendingCount} pending`);
      if (sendingCount > 0) queueParts.push(`${sendingCount} sending`);
      const queueLine = document.createElement('div');
      queueLine.className = 'member-queue-line';
      queueLine.textContent = `Host DM queue: ${queueParts.join(' · ')}`;
      btn.append(queueLine);
    }

    li.append(btn);
    els.memberList.append(li);
  }

  if (state.filterMemberId) {
    els.activeMemberFilter.classList.remove('hidden');
    els.activeMemberFilterLabel.textContent = `Member: ${state.filterMemberLabel}`;
  } else {
    els.activeMemberFilter.classList.add('hidden');
  }

  renderRecipientSelect();
}

function renderRecipientSelect() {
  els.selectRecipient.textContent = '';

  const candidates = state.members.filter((m) => m.id !== state.human.memberId);

  // Verify previously selected recipient still exists with the same member_id and alias.
  if (state.human.selectedRecipientId) {
    const match = candidates.find((m) => m.id === state.human.selectedRecipientId);
    if (!match) {
      const prevAlias = state.human.selectedRecipientAlias || 'recipient';
      const prevId = state.human.selectedRecipientId;
      state.human.selectedRecipientId = '';
      state.human.selectedRecipientAlias = '';
      if (!state.human.recipientNotice) {
        state.human.recipientNotice = `Selected recipient @${prevAlias} (#${shortId(prevId)}) is no longer active. Explicitly select a recipient before sending.`;
      }
    } else if (state.human.selectedRecipientAlias && match.alias !== state.human.selectedRecipientAlias) {
      const prevAlias = state.human.selectedRecipientAlias;
      state.human.selectedRecipientId = '';
      state.human.selectedRecipientAlias = '';
      if (!state.human.recipientNotice) {
        state.human.recipientNotice = `Selected recipient #${shortId(match.id)} changed alias from @${prevAlias} to @${match.alias}. Explicitly re-select before sending.`;
      }
    }
  }

  showError(els.recipientNotice, state.human.recipientNotice);

  const placeholder = document.createElement('option');
  placeholder.value = '';
  placeholder.textContent = candidates.length === 0 ? 'No other active members' : 'Select a recipient...';
  els.selectRecipient.append(placeholder);

  for (const m of candidates) {
    const opt = document.createElement('option');
    opt.value = m.id;
    opt.textContent = `@${m.alias} (${m.kind} · ${m.harness} · #${shortId(m.id)})`;
    els.selectRecipient.append(opt);
  }

  els.selectRecipient.value = state.human.selectedRecipientId || '';
  els.btnSendDm.disabled = state.human.busyWrite || !state.human.selectedRecipientId || candidates.length === 0;
}

function matchesTimelineFilters(item) {
  if (state.filterKind === 'dm' && item.kind !== 'dm') return false;
  if (state.filterKind === 'events' && item.kind === 'dm') return false;

  if (state.filterMemberId) {
    if (item.kind === 'dm') {
      if (item.from_id !== state.filterMemberId && item.to_id !== state.filterMemberId) {
        return false;
      }
    } else if (item.member_id !== state.filterMemberId) {
      return false;
    }
  }

  const q = state.searchQuery.trim().toLowerCase();
  if (q) {
    const haystack = [
      item.id,
      item.from,
      item.to,
      item.from_id,
      item.to_id,
      item.body,
      item.alias,
      item.previous_alias,
      item.member_id,
      item.state,
    ]
      .filter(Boolean)
      .join(' ')
      .toLowerCase();
    if (!haystack.includes(q)) return false;
  }
  return true;
}

function renderPartyElement(alias, memberId) {
  const wrap = document.createElement('span');
  wrap.className = 'dm-party';
  wrap.textContent = `@${alias || 'unknown'}`;
  if (memberId) {
    wrap.title = `member_id: ${memberId}`;
    if (aliasHasMultipleIds(alias)) {
      const qual = document.createElement('span');
      qual.className = 'dm-party-id';
      qual.textContent = ` #${shortId(memberId)}`;
      wrap.append(qual);
    }
  }
  return wrap;
}

function makeStateBadge(text, stateKey) {
  const span = document.createElement('span');
  span.className = `state-cell state-${stateKey || 'quiet'}`;
  span.textContent = text;
  return span;
}

function scrollToTimelineItem(targetId) {
  const row = els.timelineList.querySelector(`[data-item-id="${CSS.escape(targetId)}"]`);
  if (!row) return;
  row.scrollIntoView({ behavior: 'smooth', block: 'center' });
  row.classList.add('is-highlighted');
  window.setTimeout(() => row.classList.remove('is-highlighted'), 1600);
}

function renderTimeline(scrollToEnd) {
  const visible = allTimelineItems().filter(matchesTimelineFilters);
  els.timelineCount.textContent = `${visible.length} ${visible.length === 1 ? 'item' : 'items'}`;
  els.timelineList.textContent = '';

  if (visible.length === 0) {
    els.timelineEmpty.classList.remove('hidden');
    return;
  }
  els.timelineEmpty.classList.add('hidden');

  const frag = document.createDocumentFragment();
  for (const item of visible) {
    const li = document.createElement('li');
    li.dataset.itemId = item.id;

    if (item.kind === 'dm') {
      li.className = 'timeline-row';

      const head = document.createElement('div');
      head.className = 'dm-header';

      const route = document.createElement('div');
      route.className = 'dm-route';
      const arrow = document.createElement('span');
      arrow.className = 'dm-arrow';
      arrow.textContent = '→';
      route.append(
        renderPartyElement(item.from, item.from_id),
        arrow,
        renderPartyElement(item.to, item.to_id),
      );

      const timeEl = document.createElement('time');
      timeEl.className = 'dm-time';
      timeEl.textContent = formatTime(item.created);
      timeEl.title = formatDateTime(item.created);

      head.append(route, timeEl);
      li.append(head);

      if (item.reply_to) {
        const parent = state.timelineById.get(item.reply_to);
        const refBtn = document.createElement('button');
        refBtn.type = 'button';
        refBtn.className = 'dm-reply-ref';
        refBtn.addEventListener('click', () => scrollToTimelineItem(item.reply_to));

        const label = document.createElement('span');
        label.textContent = parent
          ? `Reply to @${parent.from}:`
          : `Reply to ${shortId(item.reply_to)}`;
        refBtn.append(label);

        if (parent && parent.body) {
          const excerpt = document.createElement('span');
          excerpt.className = 'dm-reply-excerpt';
          excerpt.textContent = parent.body.slice(0, 80);
          refBtn.append(excerpt);
        }
        li.append(refBtn);
      }

      const bodyP = document.createElement('p');
      bodyP.className = 'dm-body';
      bodyP.textContent = item.body || '';
      li.append(bodyP);

      const footer = document.createElement('div');
      footer.className = 'dm-footer';

      footer.append(makeStateBadge(`Delivery: ${item.state || 'unknown'}`, item.state || 'unknown'));

      if (item.acknowledged_at) {
        const ackBadge = makeStateBadge(`First ACK: ${formatTime(item.acknowledged_at)}`, 'ack');
        ackBadge.title = formatDateTime(item.acknowledged_at);
        footer.append(ackBadge);
      } else {
        const unack = document.createElement('span');
        unack.textContent = 'Not acknowledged';
        footer.append(unack);
      }

      const idSpan = document.createElement('span');
      idSpan.className = 'mono';
      idSpan.textContent = shortId(item.id);
      idSpan.title = `DM ID: ${item.id}`;
      footer.append(idSpan);

      li.append(footer);
    } else {
      li.className = 'timeline-row timeline-row-event';
      const line = document.createElement('div');
      line.className = 'event-line';

      const summary = document.createElement('span');
      summary.className = 'event-summary';
      const idQual = item.member_id ? ` (#${shortId(item.member_id)})` : '';

      if (item.kind === 'member.joined') {
        summary.textContent = `@${item.alias}${idQual} joined as ${item.member_kind || 'agent'} (${item.harness || 'unknown'}, ${item.delivery || 'unknown'})`;
      } else if (item.kind === 'member.left') {
        summary.textContent = `@${item.alias}${idQual} left the consortium`;
      } else if (item.kind === 'member.renamed') {
        summary.textContent = `@${item.previous_alias || 'unknown'} renamed to @${item.alias}${idQual}`;
      } else {
        summary.textContent = `${item.kind}${idQual}`;
      }

      const right = document.createElement('span');
      right.className = 'dm-time';
      right.textContent = formatTime(item.created);
      right.title = formatDateTime(item.created);

      line.append(summary, right);
      li.append(line);
    }

    frag.append(li);
  }

  els.timelineList.append(frag);

  if (scrollToEnd) {
    els.timelineScroll.scrollTop = els.timelineScroll.scrollHeight;
    els.btnJumpLatest.classList.add('hidden');
  }
}

// Human Participation Flows
async function refreshWhoamiAndInbox(
  capturedSessionEpoch = state.sessionEpoch,
  capturedSnapshotEpoch = state.snapshotEpoch,
) {
  if (!state.snapshot || !state.snapshot.can_participate) {
    resetHumanState();
    renderHumanPane();
    return;
  }

  const membershipEpoch = state.inboxEpoch;
  const current = () => capturedSessionEpoch === state.sessionEpoch &&
    capturedSnapshotEpoch === state.snapshotEpoch && membershipEpoch === state.inboxEpoch;
  try {
    const who = await apiJSON('Participate', { body: { action: 'whoami' } });
    if (!current()) return;
    if (who.consortium !== state.snapshot?.name) {
      clearConnection(CONNECTION_CHANGED);
      return;
    }
    if (state.human.memberId !== (who.member_id || null)) resetHumanState();
    state.human.membershipKnown = true;
    state.human.membershipError = '';
    state.human.consortium = who.consortium;
    state.human.alias = who.alias || null;
    state.human.memberId = who.member_id || null;
  } catch (err) {
    if (!current()) return;
    if (err.status === 401) {
      if (state.snapshot) state.snapshot.can_participate = false;
      resetHumanState();
      updateTopbar();
      renderHumanPane();
      return;
    }
    state.human.membershipKnown = false;
    state.human.membershipError = `Could not check membership: ${err.message}. Reconnect to retry.`;
    updateTopbar();
    renderHumanPane();
    return;
  }

  renderMembers();
  renderHumanPane();

  if (state.human.memberId) {
    await loadInbox(false);
  }
}

function rememberReceipt(id, at) {
  if (at == null) return;
  const h = state.human;
  const entry = h.inboxItems.find((item) => item.id === id);
  // An ACK may arrive between issuing a page read and seeing its first row.
  if (!entry && !h.inboxLoading) return;
  if (!h.receipts.has(id)) h.receipts.set(id, entry?.acknowledged_at ?? at);
  if (entry) entry.acknowledged_at = h.receipts.get(id);
}

function mergeInbox(items, older) {
  const h = state.human;
  const byId = new Map(h.inboxItems.map((item) => [item.id, item]));
  const added = [];
  for (const item of items) {
    const stored = byId.get(item.id);
    const at = stored?.acknowledged_at ?? h.receipts.get(item.id)
      ?? state.timelineById.get(item.id)?.acknowledged_at ?? item.acknowledged_at;
    if (stored) {
      Object.assign(stored, item, { acknowledged_at: at });
    } else {
      const row = { ...item, acknowledged_at: at };
      byId.set(item.id, row);
      added.push(row);
    }
    h.receipts.delete(item.id);
  }
  if (older) h.inboxItems = added.concat(h.inboxItems);
  else h.inboxItems = h.inboxItems.concat(added);
  h.inboxOldestId = h.inboxItems[0]?.id || null;
  return added.length;
}

async function loadInbox(loadOlder) {
  const h = state.human;
  if (!h.memberId) return;
  if (h.inboxLoading) {
    // Preserve an in-flight request for older items; coalesce live refreshes.
    if (!loadOlder) h.refreshPending = true;
    return;
  }
  let through = loadOlder ? h.inboxOldestId : null;
  if (loadOlder && (!h.inboxHasOlder || !through)) return;

  const controller = new AbortController();
  state.inboxAbort = controller;
  const current = () => state.inboxAbort === controller && !controller.signal.aborted;
  const tail = h.inboxItems.at(-1)?.id;
  h.inboxLoading = true;
  renderInbox();

  try {
    // Read backwards from a fixed boundary until the latest page overlaps
    // the loaded tail. Even after a burst of DMs we never splice across a gap.
    const pages = [];
    const boundaries = new Set();
    for (;;) {
      const page = await apiJSON('Participate', {
        body: {
          action: 'inbox', member_id: h.memberId, limit: INBOX_PAGE_LIMIT,
          latest: true, ...(through ? { through } : {}),
        },
        signal: controller.signal,
      });
      if (!current()) return;
      if (!Array.isArray(page?.items)) throw new Error('Invalid inbox page.');
      const items = page.items;
      if (through && items.at(-1)?.id !== through) throw new Error('Inbox boundary changed.');
      pages.push(items);
      if (loadOlder || !tail || items.some((item) => item.id === tail)) break;
      through = items[0]?.id;
      if (!through || items.length < INBOX_PAGE_LIMIT || boundaries.has(through)) {
        throw new Error('Could not reconcile inbox pages. Reconnect to refresh.');
      }
      boundaries.add(through);
    }
    const added = mergeInbox(pages.reverse().flat(), loadOlder);
    if (loadOlder || !tail) {
      h.inboxHasOlder = pages[0].length >= INBOX_PAGE_LIMIT && added > 0;
    }
  } catch (err) {
    if (current()) showError(els.humanAlert, `Failed to load inbox: ${err.message}`);
  } finally {
    if (current()) {
      state.inboxAbort = null;
      h.inboxLoading = false;
      h.receipts.clear();
      renderInbox();
      if (h.refreshPending) {
        h.refreshPending = false;
        void loadInbox(false);
      }
    }
  }
}

async function openInboxMessage(dmId) {
  if (!state.human.memberId) return;
  const capturedSessionEpoch = state.sessionEpoch;
  const capturedInboxEpoch = state.inboxEpoch;
  const capturedMemberId = state.human.memberId;

  showError(els.humanAlert, '');
  try {
    const result = await apiJSON('Participate', {
      body: {
        action: 'inbox',
        member_id: capturedMemberId,
        id: dmId,
      },
    });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    if (Array.isArray(result) && result.length > 0) {
      const full = result[0];
      state.human.openedBodies.set(dmId, full.body || '');
      rememberReceipt(dmId, full.acknowledged_at);
      renderInbox();
    } else {
      showError(els.humanAlert, 'Message is unavailable to this membership.');
    }
  } catch (err) {
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    showError(els.humanAlert, `Could not open message: ${err.message}`);
  }
}

async function ackInboxMessage(dmId) {
  if (!state.human.memberId) return;
  const capturedSessionEpoch = state.sessionEpoch;
  const capturedInboxEpoch = state.inboxEpoch;
  const capturedMemberId = state.human.memberId;

  showError(els.humanAlert, '');
  try {
    const res = await apiJSON('Participate', {
      body: {
        action: 'ack',
        member_id: capturedMemberId,
        id: dmId,
      },
    });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    rememberReceipt(dmId, res?.acknowledged_at);
    renderInbox();
  } catch (err) {
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    showError(els.humanAlert, `Could not record ACK: ${err.message}`);
  }
}

// The editor is outside the re-rendered list. Preserve both the textarea
// and its selection across SSE, pagination and membership count updates.
function editReply(item) {
  const h = state.human;
  if (h.busyWrite) return;
  if (h.replyTargetId) h.replyDrafts.set(h.replyTargetId, els.replyBody.value);
  h.replyTargetId = item.id;
  els.replyLabel.textContent = `Reply to @${item.from} · #${shortId(item.id)}`;
  els.replyBody.value = h.replyDrafts.get(item.id) || '';
  renderInbox();
  els.replyBody.focus();
}

function discardReply() {
  state.human.replyDrafts.delete(state.human.replyTargetId);
  state.human.replyTargetId = null;
  els.replyBody.value = '';
  els.replyLabel.textContent = '';
  els.replyForm.classList.add('hidden');
}

async function sendHumanReply(dmId, bodyText) {
  if (!state.human.memberId || state.human.busyWrite) return;
  const trimmed = bodyText.trim();
  if (!trimmed) return;

  const capturedSessionEpoch = state.sessionEpoch;
  const capturedInboxEpoch = state.inboxEpoch;
  const capturedMemberId = state.human.memberId;

  state.human.busyWrite = true;
  showError(els.humanAlert, '');
  renderInbox();

  try {
    const res = await apiJSON('Participate', {
      body: {
        action: 'reply',
        member_id: capturedMemberId,
        id: dmId,
        body: trimmed,
      },
    });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    if (state.human.replyTargetId === dmId && els.replyBody.value === bodyText) discardReply();
    if (res && res.warning) {
      showError(els.humanAlert, `Reply sent (${shortId(res.id)}), note: ${res.warning}`);
    }
    await loadInbox(false);
  } catch (err) {
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    if (err.uncertain) {
      showError(els.humanAlert, 'Reply outcome is uncertain. Check the timeline before resending.');
    } else {
      showError(els.humanAlert, `Reply rejected: ${err.message}`);
    }
  } finally {
    if (capturedSessionEpoch === state.sessionEpoch && capturedInboxEpoch === state.inboxEpoch) {
      state.human.busyWrite = false;
      renderRecipientSelect();
      renderInbox();
    }
  }
}

function renderHumanPane() {
  const canParticipate = Boolean(state.snapshot?.can_participate);
  const connected = state.streamStatus === 'Connected';
  const ready = canParticipate && connected && state.human.membershipKnown;
  els.humanObserveOnly.classList.toggle('hidden', !state.snapshot || canParticipate);
  showError(els.participationStatus, canParticipate && !ready
    ? (state.human.membershipError || (connected ? 'Checking your membership…' : 'Reconnect to participate.'))
    : '');
  if (!ready) {
    els.humanJoinSection.classList.add('hidden');
    els.humanActiveSection.classList.add('hidden');
    return;
  }

  const joined = Boolean(state.human.memberId && state.human.alias);
  els.humanJoinSection.classList.toggle('hidden', joined);
  els.humanActiveSection.classList.toggle('hidden', !joined);

  if (!joined) return;

  els.humanAliasDisplay.textContent = `@${state.human.alias}`;
  els.humanIdDisplay.textContent = `member_id: ${shortId(state.human.memberId)}`;
  els.humanIdDisplay.title = state.human.memberId;

  const isInbox = state.human.activeTab === 'inbox';
  els.humanInboxPanel.classList.toggle('hidden', !isInbox);
  els.humanComposePanel.classList.toggle('hidden', isInbox);

  for (const btn of document.querySelectorAll('[data-human-tab]')) {
    const active = btn.dataset.humanTab === state.human.activeTab;
    btn.classList.toggle('is-active', active);
    btn.setAttribute('aria-selected', String(active));
  }

  renderInbox();
  renderRecipientSelect();
}

function renderInbox() {
  els.replyForm.classList.toggle('hidden', !state.human.replyTargetId);
  els.replyBody.readOnly = state.human.busyWrite;
  els.btnCancelReply.disabled = state.human.busyWrite;
  els.btnSendReply.disabled = state.human.busyWrite;
  els.btnSendReply.textContent = state.human.busyWrite ? 'Sending…' : 'Send reply';
  els.inboxList.textContent = '';
  const items = [...state.human.inboxItems].reverse();

  els.inboxEmpty.classList.toggle('hidden', items.length > 0);
  els.btnInboxMore.classList.toggle('hidden', !state.human.inboxHasOlder);
  els.btnInboxMore.disabled = state.human.inboxLoading;
  els.btnInboxMore.textContent = state.human.inboxLoading ? 'Loading older inbox items...' : 'Load older inbox items';

  const frag = document.createDocumentFragment();
  for (const item of items) {
    const li = document.createElement('li');
    li.className = 'inbox-item';

    const head = document.createElement('div');
    head.className = 'inbox-item-head';

    const fromEl = document.createElement('span');
    fromEl.className = 'inbox-from';
    fromEl.textContent = item.kind === 'dm' ? `From @${item.from}` : item.kind;

    const timeEl = document.createElement('time');
    timeEl.className = 'dm-time';
    timeEl.textContent = formatTime(item.created);
    timeEl.title = formatDateTime(item.created);

    head.append(fromEl, timeEl);
    li.append(head);

    if (item.kind !== 'dm') {
      const evBody = document.createElement('p');
      evBody.className = 'inbox-body';
      if (item.kind === 'member.renamed') {
        evBody.textContent = `@${item.from} renamed to @${item.body}`;
      } else if (item.kind === 'member.joined') {
        evBody.textContent = `@${item.from} joined`;
      } else if (item.kind === 'member.left') {
        evBody.textContent = `@${item.from} left`;
      } else {
        evBody.textContent = item.body || item.from || '';
      }
      const meta = document.createElement('div');
      meta.className = 'inbox-meta';
      meta.append(makeStateBadge(item.state || 'quiet', 'quiet'));
      li.append(evBody, meta);
      frag.append(li);
      continue;
    }

    const openedBody = state.human.openedBodies.get(item.id);
    const bodyEl = document.createElement('p');
    bodyEl.className = 'inbox-body';
    if (openedBody !== undefined) {
      bodyEl.textContent = openedBody;
    } else {
      bodyEl.textContent = item.preview || '';
    }
    li.append(bodyEl);

    if (openedBody === undefined && item.truncated) {
      const truncNote = document.createElement('div');
      truncNote.className = 'inbox-preview-note';
      truncNote.textContent = 'Preview truncated. Open the full message before relying on details.';
      li.append(truncNote);
    }

    const meta = document.createElement('div');
    meta.className = 'inbox-meta';
    meta.append(makeStateBadge(item.state || 'manual', item.state || 'manual'));
    if (item.acknowledged_at) {
      const ackEl = makeStateBadge(`ACK ${formatTime(item.acknowledged_at)}`, 'ack');
      ackEl.title = formatDateTime(item.acknowledged_at);
      meta.append(ackEl);
    } else {
      const unack = document.createElement('span');
      unack.textContent = 'Unacknowledged';
      meta.append(unack);
    }
    li.append(meta);

    const actions = document.createElement('div');
    actions.className = 'inbox-actions';

    if (openedBody === undefined) {
      const openBtn = document.createElement('button');
      openBtn.type = 'button';
      openBtn.className = 'btn-secondary';
      openBtn.textContent = item.acknowledged_at ? 'Open full' : 'Open & ACK';
      openBtn.addEventListener('click', () => openInboxMessage(item.id));
      actions.append(openBtn);
    }

    if (!item.acknowledged_at) {
      const ackBtn = document.createElement('button');
      ackBtn.type = 'button';
      ackBtn.className = 'btn-secondary';
      ackBtn.textContent = 'ACK receipt';
      ackBtn.addEventListener('click', () => ackInboxMessage(item.id));
      actions.append(ackBtn);
    }

    const replyBtn = document.createElement('button');
    replyBtn.type = 'button';
    replyBtn.className = 'btn-secondary';
    replyBtn.textContent = state.human.replyTargetId === item.id ? 'Edit reply' :
      (state.human.replyDrafts.get(item.id) ? 'Resume reply' : 'Reply');
    replyBtn.disabled = state.human.busyWrite;
    replyBtn.addEventListener('click', () => editReply(item));
    actions.append(replyBtn);
    li.append(actions);
    frag.append(li);
  }

  els.inboxList.append(frag);
}

// Connection lifecycle. Only a server-issued generation binds the tab to a
// cookie. sessionEpoch separately invalidates outstanding work in this page.
function setConnecting(busy) {
  state.connecting = busy;
  els.btnConnect.disabled = busy;
}

function clearConnection(message = '') {
  state.sessionEpoch += 1;
  state.connected = false;
  state.host = '';
  state.generation = '';
  state.streamStatus = 'Disconnected';
  closeEventSource();
  resetObservationState();
  resetHumanState();
  state.searchQuery = '';
  els.inputSearch.value = '';
  els.activeMemberFilterLabel.textContent = '';
  els.btnJumpLatest.classList.add('hidden');
  els.metaConsortium.textContent = '';
  selectPane('timeline');
  selectFilter('all');
  renderMembers();
  setStreamBanner('');
  setConnecting(false);
  updateTopbar();
  showError(els.connectError, message);
}

function attachConnection(info) {
  if (!info?.connected || typeof info.generation !== 'string' || !info.generation) {
    throw new Error('Missing connection information. Reload to check the current session.');
  }
  state.generation = info.generation;
  state.connected = true;
  state.host = info.host || '';
}

async function connectWithPayload(payload) {
  if (state.connecting || state.connected) return;
  clearConnection();
  const epoch = state.sessionEpoch;
  setConnecting(true);
  els.inputKey.value = '';
  try {
    const res = await apiJSON('Connect', { body: payload });
    if (epoch !== state.sessionEpoch) return;
    attachConnection(res);
    await startObserveStream(true);
  } catch (err) {
    if (epoch === state.sessionEpoch) clearConnection(err.message);
  } finally {
    if (epoch === state.sessionEpoch) setConnecting(false);
  }
}

async function disconnectSession(message = '') {
  const generation = state.generation;
  clearConnection(message);
  if (!generation) return;
  const epoch = state.sessionEpoch;
  setConnecting(true);
  try {
    await apiJSON('Disconnect', { generation });
  } catch (err) {
    if (epoch === state.sessionEpoch) {
      showError(els.connectError, message || `Could not confirm disconnect: ${err.message}`);
    }
  } finally {
    if (epoch === state.sessionEpoch) setConnecting(false);
  }
}

// Event Listeners
const notices = document.getElementById('notices');
const noticeText = document.getElementById('notices-content');
const noticePicker = document.getElementById('notice-picker');
document.getElementById('close-notices').addEventListener('click', () => notices.close());
document.getElementById('btn-notices').addEventListener('click', async () => {
  notices.showModal();
  if (noticePicker.options.length) return;
  try {
    const response = await fetch('/notices.json');
    if (!response.ok) throw new Error();
    const entries = await response.json();
    // Lay out one notice at a time. The Linux runtime includes several MB.
    for (const name of Object.keys(entries)) noticePicker.add(new Option(name, name));
    const show = () => {
      noticeText.textContent = entries[noticePicker.value];
      noticeText.scrollTop = 0;
    };
    noticePicker.addEventListener('change', show);
    noticePicker.disabled = false;
    show();
  } catch {
    noticeText.textContent = 'Unable to load the bundled notices.';
  }
});

els.connectForm.addEventListener('submit', (e) => {
  e.preventDefault();
  connectWithPayload({
    host: els.inputHost.value.trim(),
    key: els.inputKey.value.trim(),
  });
});

els.btnReconnect.addEventListener('click', () => {
  if (state.connected) {
    startObserveStream(false);
  }
});

els.btnDisconnect.addEventListener('click', () => {
  disconnectSession();
});

els.btnLoadMoreHistory.addEventListener('click', () => {
  if (!state.loadingHistory && state.historyIncomplete) {
    fetchHistoryPages(state.sessionEpoch, state.snapshotEpoch, false);
  }
});

function selectFilter(kind) {
  state.filterKind = kind;
  for (const btn of document.querySelectorAll('[data-filter]')) {
    const active = btn.dataset.filter === kind;
    btn.classList.toggle('is-active', active);
    btn.setAttribute('aria-pressed', String(active));
  }
  renderTimeline(false);
}

for (const btn of document.querySelectorAll('[data-filter]')) {
  btn.addEventListener('click', () => selectFilter(btn.dataset.filter));
}

els.inputSearch.addEventListener('input', () => {
  state.searchQuery = els.inputSearch.value;
  renderTimeline(false);
});

els.btnClearMemberFilter.addEventListener('click', () => {
  state.filterMemberId = '';
  state.filterMemberLabel = '';
  renderMembers();
  renderTimeline(false);
});

els.btnJumpLatest.addEventListener('click', () => {
  els.timelineScroll.scrollTop = els.timelineScroll.scrollHeight;
  els.btnJumpLatest.classList.add('hidden');
});

els.timelineScroll.addEventListener('scroll', () => {
  if (isNearBottom(els.timelineScroll)) {
    els.btnJumpLatest.classList.add('hidden');
  }
});

function selectPane(pane) {
  els.workspaceView.dataset.activePane = pane;
  for (const button of document.querySelectorAll('[data-pane]')) {
    const active = button.dataset.pane === pane;
    button.classList.toggle('is-active', active);
    button.setAttribute('aria-selected', String(active));
  }
}

for (const tabBtn of document.querySelectorAll('[data-pane]')) {
  tabBtn.addEventListener('click', () => selectPane(tabBtn.dataset.pane));
}

for (const tabBtn of document.querySelectorAll('[data-human-tab]')) {
  tabBtn.addEventListener('click', () => {
    state.human.activeTab = tabBtn.dataset.humanTab;
    renderHumanPane();
  });
}

els.selectRecipient.addEventListener('change', () => {
  const chosenId = els.selectRecipient.value;
  const member = state.members.find((m) => m.id === chosenId && m.id !== state.human.memberId);
  if (member) {
    state.human.selectedRecipientId = member.id;
    state.human.selectedRecipientAlias = member.alias;
    state.human.recipientNotice = '';
  } else {
    state.human.selectedRecipientId = '';
    state.human.selectedRecipientAlias = '';
  }
  showError(els.recipientNotice, state.human.recipientNotice);
  els.btnSendDm.disabled = state.human.busyWrite || !state.human.selectedRecipientId;
});

els.joinForm.addEventListener('submit', async (e) => {
  e.preventDefault();
  if (!state.human.membershipKnown || state.streamStatus !== 'Connected' || state.human.memberId) return;
  const alias = els.inputAlias.value.trim();
  if (!alias) return;

  const capturedSessionEpoch = state.sessionEpoch;
  const capturedSnapshotEpoch = state.snapshotEpoch;

  showError(els.joinError, '');
  els.btnJoin.disabled = true;
  try {
    await apiJSON('Participate', { body: { action: 'join', alias } });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
      return;
    }
    await refreshWhoamiAndInbox(capturedSessionEpoch, capturedSnapshotEpoch);
  } catch (err) {
    if (capturedSessionEpoch === state.sessionEpoch && capturedSnapshotEpoch === state.snapshotEpoch) {
      showError(els.joinError, err.message);
    }
  } finally {
    if (capturedSessionEpoch === state.sessionEpoch) {
      els.btnJoin.disabled = false;
    }
  }
});

els.btnLeave.addEventListener('click', async () => {
  if (!state.human.memberId) return;
  if (!state.human.membershipKnown || state.streamStatus !== 'Connected') return;
  const capturedSessionEpoch = state.sessionEpoch;
  const capturedSnapshotEpoch = state.snapshotEpoch;
  const leavingId = state.human.memberId;

  showError(els.humanAlert, '');
  els.btnLeave.disabled = true;
  try {
    await apiJSON('Participate', {
      body: { action: 'leave', member_id: leavingId },
    });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedSnapshotEpoch !== state.snapshotEpoch) {
      return;
    }
    if (state.human.memberId && state.human.memberId !== leavingId) return;
    resetHumanState();
    await refreshWhoamiAndInbox(capturedSessionEpoch, capturedSnapshotEpoch);
  } catch (err) {
    if (capturedSessionEpoch === state.sessionEpoch && capturedSnapshotEpoch === state.snapshotEpoch) {
      showError(els.humanAlert, `Leave failed: ${err.message}`);
    }
  } finally {
    if (capturedSessionEpoch === state.sessionEpoch) {
      els.btnLeave.disabled = false;
    }
  }
});

els.btnRefreshInbox.addEventListener('click', () => {
  showError(els.humanAlert, '');
  loadInbox(false);
});

els.btnInboxMore.addEventListener('click', () => {
  loadInbox(true);
});

els.replyForm.addEventListener('submit', (e) => {
  e.preventDefault();
  if (state.human.replyTargetId) void sendHumanReply(state.human.replyTargetId, els.replyBody.value);
});

els.btnCancelReply.addEventListener('click', () => {
  if (state.human.busyWrite) return;
  discardReply();
  renderInbox();
});

els.inputDmBody.addEventListener('input', () => { state.human.composeRevision += 1; });

els.composeForm.addEventListener('submit', async (e) => {
  e.preventDefault();
  if (!state.human.memberId || state.human.busyWrite) return;

  const recipientId = state.human.selectedRecipientId;
  const recipient = state.members.find((m) => m.id === recipientId && m.id !== state.human.memberId);
  if (!recipient) {
    state.human.selectedRecipientId = '';
    state.human.selectedRecipientAlias = '';
    state.human.recipientNotice = 'Selected recipient is no longer available. Explicitly choose a recipient before sending.';
    renderRecipientSelect();
    return;
  }

  const revision = state.human.composeRevision;
  const draft = els.inputDmBody.value;
  const body = draft.trim();
  if (!body) return;

  const capturedSessionEpoch = state.sessionEpoch;
  const capturedInboxEpoch = state.inboxEpoch;
  const capturedMemberId = state.human.memberId;

  state.human.busyWrite = true;
  els.btnSendDm.disabled = true;
  renderInbox();
  showError(els.humanAlert, '');
  showError(els.composeStatus, '');

  try {
    const res = await apiJSON('Participate', {
      body: {
        action: 'send',
        member_id: capturedMemberId,
        alias: recipient.alias,
        to_id: recipient.id,
        body,
      },
    });
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    if (state.human.composeRevision === revision && els.inputDmBody.value === draft &&
        state.human.selectedRecipientId === recipientId) {
      els.inputDmBody.value = '';
    }
    const msg = res && res.warning
      ? `Sent to @${recipient.alias} (#${shortId(recipient.id)}, DM ${shortId(res.id)}). Warning: ${res.warning}`
      : `Sent to @${recipient.alias} (#${shortId(recipient.id)}, DM ${shortId(res.id)} · ${res.state || 'submitted'}).`;
    showError(els.composeStatus, msg);
  } catch (err) {
    if (capturedSessionEpoch !== state.sessionEpoch || capturedInboxEpoch !== state.inboxEpoch) {
      return;
    }
    if (err.uncertain) {
      showError(els.humanAlert, 'Send outcome is uncertain. Check the timeline before resending.');
    } else {
      showError(els.humanAlert, `Send rejected: ${err.message}`);
    }
  } finally {
    if (capturedSessionEpoch === state.sessionEpoch && capturedInboxEpoch === state.inboxEpoch) {
      state.human.busyWrite = false;
      renderInbox();
      renderRecipientSelect();
    }
  }
});

// Close SSE cleanly on page unload so upstream immediately decrements observer_count.
window.addEventListener('pagehide', () => {
  closeEventSource();
});

// Boot: check if local backend already has an active session (e.g. after browser refresh).
async function init() {
  const epoch = state.sessionEpoch;
  setConnecting(true);
  try {
    const status = await apiJSON('Status');
    if (epoch !== state.sessionEpoch) return;
    if (status.default_host && !els.inputHost.value) els.inputHost.value = status.default_host;
    if (status.connected) {
      attachConnection(status);
      await startObserveStream(true);
    }
  } catch (err) {
    if (epoch === state.sessionEpoch) clearConnection(err.message);
  } finally {
    if (epoch === state.sessionEpoch) {
      setConnecting(false);
      updateTopbar();
    }
  }
}

init();
updates.start();
