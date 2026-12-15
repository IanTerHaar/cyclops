'use strict';

const form = document.getElementById('login');
const errorBox = document.getElementById('error');

form.addEventListener('submit', async (ev) => {
  ev.preventDefault();
  errorBox.hidden = true;
  const button = form.querySelector('button');
  button.disabled = true;
  try {
    const res = await fetch('/login', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Cyclops': '1' },
      body: JSON.stringify({ username: form.username.value, password: form.password.value }),
    });
    if (res.ok) {
      location.replace('/');
      return;
    }
    const data = await res.json().catch(() => null);
    throw new Error((data && data.error) || `Login failed (${res.status})`);
  } catch (err) {
    errorBox.textContent = err.message;
    errorBox.hidden = false;
    form.password.select();
  } finally {
    button.disabled = false;
  }
});
