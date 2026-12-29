const body = location.hash.slice(1);
history.replaceState(null, '', '/open');
const response = await fetch('/api/open', { method: 'POST', headers: { 'X-Lynk': '1' }, body });
if (response.ok) location.replace('/');
else document.querySelector('p').textContent = await response.text();
