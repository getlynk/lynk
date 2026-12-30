// Lucide, https://lucide.dev, ISC license
const ICONS = {
  'hard-drive':
    '<line x1="22" x2="2" y1="12" y2="12" /> <path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z" /> <line x1="6" x2="6.01" y1="16" y2="16" /> <line x1="10" x2="10.01" y1="16" y2="16" />',
  sliders:
    '<path d="M21 4h-7M10 4H3M21 12H12M8 12H3M21 20h-5M12 20H3M14 2v4M8 10v4M16 18v4M10 4h4M8 12h4M12 20h4"/>',
  'arrow-left': '<path d="m12 19-7-7 7-7" /> <path d="M19 12H5" />',
  plus: '<path d="M5 12h14" /> <path d="M12 5v14" />',
  'chevron-right': '<path d="m9 18 6-6-6-6" />',
  'chevron-down': '<path d="m6 9 6 6 6-6" />',
  'chevron-up': '<path d="m18 15-6-6-6 6" />',
  download:
    '<path d="M12 15V3" /> <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" /> <path d="m7 10 5 5 5-5" />',
  info: '<circle cx="12" cy="12" r="10" /> <path d="M12 16v-4" /> <path d="M12 8h.01" />',
  pencil:
    '<path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0' +
    ' .623.622l4.353-1.32a2 2 0 0 0 .83-.497z" /> <path d="m15 5 4 4" />',
  'rotate-cw': '<path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8" /> <path d="M21 3v5h-5" />',
  'trash-2':
    '<path d="M10 11v6" /> <path d="M14 11v6" /> <path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6" />' +
    ' <path d="M3 6h18" /> <path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" />',
  'app-window':
    '<rect x="2" y="4" width="20" height="16" rx="2" /> <path d="M14 4v4" /> <path d="M18 4v4" />' +
    ' <path d="M2 8h20" />',
  'arrow-up-right': '<path d="M7 7h10v10" /> <path d="M7 17 17 7" />',
  'calendar-clock':
    '<path d="M16 2v3" /> <path d="M17 15.5v1.7l1 .625" />' +
    ' <path d="M21 8.936V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h3.935" />' +
    ' <path d="M3 9h9.873" /> <path d="M8 2v3" /> <circle cx="17" cy="17" r="5" />',
  webhook:
    '<path d="M18 7a6 6 0 1 0-10 4l-3 6"/><path d="M7 13a4.5 4.5 0 1 0 3 5h8"/>' +
    '<path d="M14 20a4.5 4.5 0 1 0 2-7l-4-7"/>',
  workflow:
    '<rect width="8" height="8" x="3" y="3" rx="2" /> <path d="M7 11v4a2 2 0 0 0 2 2h4" />' +
    ' <rect width="8" height="8" x="13" y="13" rx="2" />',
  'circle-alert':
    '<circle cx="12" cy="12" r="10" /> <line x1="12" x2="12" y1="8" y2="12" />' +
    ' <line x1="12" x2="12.01" y1="16" y2="16" />',
  container:
    '<path d="M22 7.7c0-.6-.4-1.2-.8-1.5l-6.3-3.9a1.72 1.72 0 0 0-1.7 0l-10.3 6c-.5.2-.9.8-.9 1.4v6.6c0' +
    ' .5.4 1.2.8 1.5l6.3 3.9a1.72 1.72 0 0 0 1.7 0l10.3-6c.5-.3.9-1 .9-1.5Z" />' +
    ' <path d="M10 21.9V14L2.1 9.1" /> <path d="m10 14 11.9-6.9" /> <path d="M14 19.8v-8.1" />' +
    ' <path d="M18 17.5V9.4" />',
  copy:
    '<rect width="14" height="14" x="8" y="8" rx="2" ry="2" />' +
    ' <path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2" />',
  ellipsis: '<circle cx="12" cy="12" r="1" /> <circle cx="19" cy="12" r="1" /> <circle cx="5" cy="12" r="1" />',
  'file-text':
    '<path d="M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20' +
    ' 8v12a2 2 0 0 1-2 2z" /> <path d="M14 2v5a1 1 0 0 0 1 1h5" /> <path d="M10 9H8" />' +
    ' <path d="M16 13H8" /> <path d="M16 17H8" />',
  globe:
    '<circle cx="12" cy="12" r="10" /> <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20" />' +
    ' <path d="M2 12h20" />',
  history:
    '<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8" /> <path d="M3 3v5h5" />' +
    ' <path d="M12 7v5l4 2" />',
  house:
    '<path d="M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8" />' +
    ' <path d="M3 10a2 2 0 0 1 .709-1.528l7-6a2 2 0 0 1 2.582 0l7 6A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2' +
    ' 2 0 0 1-2-2z" />',
  laptop:
    '<path d="M18 5a2 2 0 0 1 2 2v8.526a2 2 0 0 0 .212.897l1.068 2.127a1 1 0 0 1-.9 1.45H3.62a1 1 0 0' +
    ' 1-.9-1.45l1.068-2.127A2 2 0 0 0 4 15.526V7a2 2 0 0 1 2-2z" /> <path d="M20.054 15.987H3.946" />',
  'layout-grid':
    '<rect width="7" height="7" x="3" y="3" rx="1" /> <rect width="7" height="7" x="14" y="3" rx="1" />' +
    ' <rect width="7" height="7" x="14" y="14" rx="1" /> <rect width="7" height="7" x="3" y="14" rx="1" />',
  link:
    '<path d="m11 6 1.5-1.5a5 5 0 0 1 8.415 3.51A5 5 0 0 1 19.5 11.5L18 13" />' +
    ' <path d="m13 18-1.5 1.5a5 5 0 0 1-8.415-3.51A5 5 0 0 1 4.5 12.5L6 11" /> <path d="m9 15 6-6" />',
  list:
    '<path d="M3 5h.01" /> <path d="M3 12h.01" /> <path d="M3 19h.01" /> <path d="M8 5h13" />' +
    ' <path d="M8 12h13" /> <path d="M8 19h13" />',
  lock: '<rect width="18" height="11" x="3" y="11" rx="2" ry="2" /> <path d="M7 11V7a5 5 0 0 1 10 0v4" />',
  menu: '<path d="M4 5h16" /> <path d="M4 12h16" /> <path d="M4 19h16" />',
  'message-square':
    '<path d="M22 17a2 2 0 0 1-2 2H6.828a2 2 0 0 0-1.414.586l-2.202 2.202A.71.71 0 0 1 2 21.286V5a2 2 0' +
    ' 0 1 2-2h16a2 2 0 0 1 2 2z" />',
  'panel-left': '<rect width="18" height="18" x="3" y="3" rx="2" /> <path d="M9 3v18" />',
  pause: '<rect x="14" y="3" width="5" height="18" rx="1" /> <rect x="5" y="3" width="5" height="18" rx="1" />',
  play: '<path d="M5 5a2 2 0 0 1 3.008-1.728l11.997 6.998a2 2 0 0 1 .003 3.458l-12 7A2 2 0 0 1 5 19z" />',
  search: '<path d="m21 21-4.34-4.34" /> <circle cx="11" cy="11" r="8" />',
  server:
    '<rect width="20" height="8" x="2" y="2" rx="2" ry="2" />' +
    ' <rect width="20" height="8" x="2" y="14" rx="2" ry="2" /> <line x1="6" x2="6.01" y1="6" y2="6" />' +
    ' <line x1="6" x2="6.01" y1="18" y2="18" />',
  smartphone: '<rect x="6" y="2" width="12" height="20" rx="2" ry="2" /> <path d="M12 18h.01" />',
  square: '<rect width="18" height="18" x="3" y="3" rx="2" />',
  x: '<path d="M18 6 6 18" /> <path d="m6 6 12 12" />',
};
export const icon = (n, c = '') =>
  `<svg class="i ${c}" viewBox="0 0 24 24" aria-hidden="true">${ICONS[n] || ''}</svg>`;
export const LOGO =
  '<svg class="logo" viewBox="0 0 526 200" role="img" aria-label="LYNK"><path d="M0 0L32.17 0L50' +
  ' 29.71L50 150L104 150L104 200L0 200ZM45 0L100.98 0L140 65.04L179.02 0L235 0L165 116.67L165 200L115' +
  ' 200L115 116.67ZM230 29.71L247.83 0L286 0L350 110L350 0L400 0L400 83.49L465.13 0L526 0L448 100L526' +
  ' 200L465.13 200L400 116.51L400 200L344 200L280 90L280 200L230 200Z"/></svg>'; // brand/logo.py draws it
