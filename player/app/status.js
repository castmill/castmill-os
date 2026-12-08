'use strict';
// Local status page, shown while the Castmill device app can't be loaded.
// Receives state from the main process (preload exposes window.castmillKiosk).

const $ = (id) => document.getElementById(id);

const HEADLINES = {
  starting: ['Starting…', ''],
  'invalid-player-url': ['Configuration error', 'The Castmill address configured on this device is not allowed.'],
  offline: ['Cannot reach Castmill', 'Retrying automatically. Check the network connection.'],
};

function render(s) {
  const a = s.agent || {};
  let [headline, detail] = HEADLINES[s.reason] || ['', ''];
  if (!s.agentConnected) {
    headline = 'Starting…';
    detail = 'Waiting for the device agent.';
  }
  if (s.detail) detail = s.detail;
  if (s.reason === 'offline' && a.backend_error) detail = a.backend_error;
  $('headline').textContent = headline;
  $('detail').textContent = detail;
  $('device').textContent = a.device_name || '–';
  $('output').textContent = s.output || '–';
  $('version').textContent = a.os_version || '–';
  $('online').textContent = a.online ? 'reachable' : 'not reachable';
  $('dev').hidden = !a.dev_image;
}

window.castmillKiosk?.onState(render);

// ---- On-screen Wi-Fi setup (only while Castmill can't be reached) ----------

const wifi = { visible: false, selected: null, timer: null, busy: false };

// Signal strength and "secured" are drawn, not written: the image has no
// font with block or emoji characters, which showed as empty boxes.
const SVG = 'http://www.w3.org/2000/svg';

function signalLevel(signal) {
  return signal >= 70 ? 4 : signal >= 45 ? 3 : signal >= 20 ? 2 : 1;
}

function signalIcon(signal) {
  const el = document.createElement('span');
  el.className = `signal level-${signalLevel(signal)}`;
  el.setAttribute('role', 'img');
  el.setAttribute('aria-label', `Signal ${signalLevel(signal)} of 4`);
  for (let i = 0; i < 4; i++) el.appendChild(document.createElement('i'));
  return el;
}

function lockIcon() {
  const svg = document.createElementNS(SVG, 'svg');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('class', 'lock');
  svg.setAttribute('role', 'img');
  svg.setAttribute('aria-label', 'Password needed');
  const body = document.createElementNS(SVG, 'rect');
  for (const [k, v] of Object.entries({ x: 3, y: 7, width: 10, height: 8, rx: 1.5 })) body.setAttribute(k, v);
  const shackle = document.createElementNS(SVG, 'path');
  shackle.setAttribute('d', 'M5 7V5a3 3 0 0 1 6 0v2');
  svg.append(body, shackle);
  return svg;
}

function wifiMessage(text) {
  $('wifi-message').textContent = text;
}

function selectNetwork(net) {
  wifi.selected = net; // null: "Other network"
  $('wifi-form').hidden = false;
  $('wifi-ssid-label').hidden = net !== null;
  $('wifi-psk-label').hidden = net !== null && !net.secure;
  $('wifi-ssid').value = '';
  $('wifi-psk').value = '';
  wifiMessage(net ? `Selected: ${net.ssid}` : '');
  (net === null ? $('wifi-ssid') : net.secure ? $('wifi-psk') : $('wifi-join')).focus();
}

function renderNetworks(networks) {
  const list = $('wifi-networks');
  list.replaceChildren();
  for (const net of [...networks, null]) {
    const li = document.createElement('li');
    const b = document.createElement('button');
    b.type = 'button';
    const name = document.createElement('span');
    name.className = 'ssid';
    name.textContent = net ? net.ssid : 'Other network…';
    b.appendChild(name);
    if (net) {
      if (net.active) {
        const note = document.createElement('span');
        note.className = 'note';
        note.textContent = 'connected';
        b.appendChild(note);
      }
      if (net.secure) b.appendChild(lockIcon());
      b.appendChild(signalIcon(net.signal));
    }
    b.addEventListener('click', () => selectNetwork(net));
    li.appendChild(b);
    list.appendChild(li);
  }
}

async function refreshWiFi() {
  if (!wifi.visible || wifi.busy || !$('wifi-form').hidden) return;
  try {
    const s = await window.castmillKiosk.wifiStatus();
    if (!s.available) {
      $('wifi').hidden = true;
      return;
    }
    $('wifi').hidden = s.online;
    renderNetworks(s.networks || []);
    if (!s.networks?.length) wifiMessage('Searching for networks…');
  } catch (e) {
    wifiMessage(String(e.message || e).replace(/^Error invoking remote method '[^']+': (Error: )?/, ''));
  }
}

function showWiFi(show) {
  if (show === wifi.visible) return;
  wifi.visible = show;
  clearInterval(wifi.timer);
  if (!show) {
    $('wifi').hidden = true;
    return;
  }
  void refreshWiFi();
  wifi.timer = setInterval(refreshWiFi, 20_000);
}

$('wifi-cancel').addEventListener('click', () => {
  $('wifi-form').hidden = true;
  wifiMessage('');
  void refreshWiFi();
});

$('wifi-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const net = wifi.selected;
  const ssid = net ? net.ssid : $('wifi-ssid').value.trim();
  const psk = $('wifi-psk').value;
  if (!ssid) {
    wifiMessage('Enter the network name.');
    return;
  }
  wifi.busy = true;
  $('wifi-join').disabled = true;
  wifiMessage(`Connecting to ${ssid}…`);
  try {
    await window.castmillKiosk.wifiConnect(ssid, psk, net === null);
    wifiMessage(`Connected to ${ssid}. Reaching Castmill…`);
    $('wifi-form').hidden = true;
  } catch (e) {
    wifiMessage(String(e.message || e).replace(/^Error invoking remote method '[^']+': (Error: )?/, ''));
  } finally {
    wifi.busy = false;
    $('wifi-join').disabled = false;
  }
});

window.castmillKiosk?.onState((s) => showWiFi(s.reason === 'offline' && !!s.agentConnected));
