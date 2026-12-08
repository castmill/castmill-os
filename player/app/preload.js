'use strict';
// Preload (isolated world, sandboxed). Runs for every page.
//
// - Reports a frame heartbeat to the main process.
// - Exposes window.castmillOS (bridge version 1) to web pages: the Castmill
//   device app uses it as its Machine (docs/castmill-integration.md). The main
//   process answers only the main frame of the Castmill origin.
// - Gives the local status page (file://) state updates and, while the
//   device is offline, the on-screen Wi-Fi setup.

const { ipcRenderer, contextBridge } = require('electron');

// Frame heartbeat: at most every 2 s, only while frames are being produced.
let last = 0;
function tick(ts) {
  if (ts - last >= 2000) {
    last = ts;
    ipcRenderer.send('castmill:frame');
  }
  requestAnimationFrame(tick);
}
requestAnimationFrame(tick);

// Identify (ADR-0013): a large number over the content for 30 s, one per
// screen of a video wall. Styles are set through the CSSOM, which a page's
// Content-Security-Policy doesn't restrict.
const IDENTIFY_MS = 30_000;
let identifyBox = null;
let identifyTimer = null;
ipcRenderer.on('castmill:identify', (_e, marks) => {
  identifyBox?.remove();
  clearTimeout(identifyTimer);
  if (!Array.isArray(marks) || !document.documentElement) return;
  identifyBox = document.createElement('div');
  Object.assign(identifyBox.style, { position: 'fixed', inset: '0', zIndex: '2147483647', pointerEvents: 'none' });
  for (const m of marks.slice(0, 16)) {
    const cell = document.createElement('div');
    const whole = !(m.w > 0 && m.h > 0);
    const h = whole ? window.innerHeight : m.h;
    Object.assign(cell.style, {
      position: 'absolute',
      left: `${whole ? 0 : m.x}px`,
      top: `${whole ? 0 : m.y}px`,
      width: whole ? '100%' : `${m.w}px`,
      height: whole ? '100%' : `${m.h}px`,
      display: 'flex',
      alignItems: 'center',
      justifyContent: 'center',
      boxSizing: 'border-box',
      border: `${Math.round(h / 60)}px solid #fff`,
      background: 'rgba(0, 0, 0, 0.75)',
      color: '#fff',
      font: `bold ${Math.round(h * 0.6)}px sans-serif`,
    });
    cell.textContent = String(Number(m.n) || '');
    identifyBox.appendChild(cell);
  }
  document.documentElement.appendChild(identifyBox);
  identifyTimer = setTimeout(() => identifyBox?.remove(), IDENTIFY_MS);
});

if (location.protocol === 'https:' || location.protocol === 'http:') {
  contextBridge.exposeInMainWorld(
    'castmillOS',
    Object.freeze({
      version: 1,
      call: (method, ...args) => ipcRenderer.invoke('castmill:machine', String(method), args),
    }),
  );
}

if (location.protocol === 'file:') {
  contextBridge.exposeInMainWorld('castmillKiosk', {
    onState: (cb) => ipcRenderer.on('castmill:state', (_e, s) => cb(s)),
    wifiStatus: () => ipcRenderer.invoke('castmill:wifi', 'status'),
    wifiConnect: (ssid, psk, hidden) =>
      ipcRenderer.invoke('castmill:wifi', 'connect', { ssid: String(ssid), psk: String(psk), hidden: !!hidden }),
  });
}
