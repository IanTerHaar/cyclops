'use strict';

const form = document.getElementById('login');
const errorBox = document.getElementById('error');
const errorText = document.getElementById('error-text');
const caps = document.getElementById('caps');
const button = form.querySelector('button[type="submit"]');

function showError(message, field) {
  errorText.textContent = message;
  errorBox.hidden = false;
  for (const el of [form.username, form.password]) el.removeAttribute('aria-invalid');
  if (field) {
    field.setAttribute('aria-invalid', 'true');
    field.focus();
    field.select();
  }
}

for (const el of [form.username, form.password]) {
  el.addEventListener('input', () => el.removeAttribute('aria-invalid'));
}

form.password.addEventListener('keyup', (e) => {
  caps.hidden = !(e.getModifierState && e.getModifierState('CapsLock'));
});
form.password.addEventListener('blur', () => { caps.hidden = true; });

form.addEventListener('submit', async (ev) => {
  ev.preventDefault();
  if (button.disabled) return;
  errorBox.hidden = true;

  if (!form.username.value.trim()) {
    showError('Enter your username.', form.username);
    return;
  }
  if (!form.password.value) {
    showError('Enter your password.', form.password);
    return;
  }

  button.disabled = true;
  button.classList.add('is-busy');
  button.setAttribute('aria-busy', 'true');
  try {
    let res;
    try {
      res = await fetch('/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-Cyclops': '1' },
        body: JSON.stringify({ username: form.username.value, password: form.password.value }),
      });
    } catch {
      throw new Error('Could not reach Cyclops. Check that it is running and try again.');
    }
    if (res.ok) {
      location.replace('/');
      return;
    }
    const data = await res.json().catch(() => null);
    let message = (data && data.error) || `Login failed (${res.status}).`;
    message = message[0].toUpperCase() + message.slice(1);
    if (!/[.!?]$/.test(message)) message += '.';
    showError(message, res.status === 401 ? form.password : null);
  } catch (err) {
    showError(err.message, null);
  } finally {
    button.disabled = false;
    button.classList.remove('is-busy');
    button.removeAttribute('aria-busy');
  }
});
