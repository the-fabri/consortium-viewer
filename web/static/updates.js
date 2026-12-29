// Release metadata is independent of the observation session. The host
// version stays in this window and never becomes part of an update request.
function createUpdatePanel(transport) {
  const byId = id => document.getElementById(id);
  const dialog = byId('updates-dialog');
  const count = byId('update-count');
  const automatic = byId('auto-updates');
  const checkNow = byId('check-updates');
  const status = byId('check-status');
  const day = 24 * 60 * 60 * 1000;
  let report;
  let host = null;
  let busy = false;
  let checked = false;
  let timer;

  function version(value) {
    if (typeof value !== 'string' || !/^v?(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})$/.test(value)) return '';
    return value.startsWith('v') ? value : 'v' + value;
  }

  function newer(tag, current) {
    if (!tag || !current) return false;
    const local = current.slice(1).split('.').map(Number);
    const remote = tag.slice(1).split('.').map(Number);
    const index = local.findIndex((n, i) => n !== remote[i]);
    return index >= 0 && remote[index] > local[index];
  }

  function row(id, repo) {
    const label = byId(id + '-version');
    const state = byId(id + '-status');
    const link = byId(id + '-release');
    const hint = byId(id + '-upgrade');
    if (transport.openRelease) {
      link.addEventListener('click', async event => {
        event.preventDefault();
        try {
          await transport.openRelease(link.href);
        } catch {
          status.textContent = 'Could not open release notes.';
        }
      });
    }
    return (current, fallback) => {
      const tag = version(report?.releases?.[id]?.tag);
      const available = newer(tag, current);
      label.textContent = current || fallback;
      state.textContent = !current || report?.disabled ? ''
        : available ? tag + ' available'
        : tag ? 'No newer release'
        : busy ? 'Checking…' : checked ? 'Unavailable' : 'Not checked';
      state.classList.toggle('available', available);
      hint.classList.toggle('hidden', !available);
      link.classList.toggle('hidden', !available);
      // Never open a URL supplied by the host, the feed or the local cache.
      if (available) link.href = 'https://github.com/the-fabri/' + repo + '/releases/tag/' + tag;
      else link.removeAttribute('href');
      return Number(available);
    };
  }

  const viewerRow = row('viewer', 'consortium-viewer');
  const hostRow = row('host', 'consortium');

  function render() {
    const total = viewerRow(version(report?.version), report ? 'Development build' : 'Unknown version')
      + hostRow(host, host === null ? 'Connect to a host' : 'Version not shared');
    count.textContent = total ? String(total) : '';
    count.classList.toggle('hidden', !total);
    checkNow.disabled = automatic.disabled = busy || !!report?.disabled;
    if (!busy) automatic.checked = !!report?.automatic;
  }

  function checkedAt() {
    const releases = report?.releases;
    return Math.min(releases?.viewer?.checked_at || 0, releases?.host?.checked_at || 0) * 1000;
  }

  async function request(action, options = {}) {
    if (busy) return false;
    busy = true;
    window.clearTimeout(timer);
    status.textContent = action === 'configure' ? 'Saving…' : 'Checking…';
    render();
    try {
      report = await transport.updates({ action, ...options });
      checked = checked || action === 'manual' || (action === 'auto' && report.automatic);
      const time = checkedAt();
      status.textContent = report.disabled ? 'Checks disabled for this launch.'
        : report.settings_error ? 'Could not read preferences. Automatic checks are off.'
        : time ? 'Last checked ' + new Date(time).toLocaleString()
        : checked ? 'Some release information is unavailable.' : '';
      return true;
    } catch {
      status.textContent = action === 'configure' ? 'Could not save preference.' : 'Update service unavailable.';
      return false;
    } finally {
      busy = false;
      render();
      if (report?.automatic && !report.disabled) {
        const due = checkedAt() + day - Date.now();
        const next = due > 0 && due <= day ? due : day;
        timer = window.setTimeout(() => request('auto'), next);
      }
    }
  }

  byId('btn-updates').addEventListener('click', () => dialog.showModal());
  byId('close-updates').addEventListener('click', () => dialog.close());
  checkNow.addEventListener('click', () => request('manual'));
  async function sync(action, options) {
    if (await request(action, options) && report.automatic) await request('auto');
  }
  automatic.addEventListener('change', () => sync('configure', { automatic: automatic.checked }));

  return {
    start: () => sync('status'),
    setHost(value) {
      const next = value === null ? null : version(value);
      if (host !== next) {
        host = next;
        render();
      }
    },
  };
}
