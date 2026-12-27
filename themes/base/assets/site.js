/* Menü und Formular. Ohne JavaScript bleibt beides benutzbar. */
(function () {
  'use strict';
  document.documentElement.classList.add('js');
  var toggle = document.querySelector('.menu-toggle');
  var nav = document.getElementById('navigation');
  if (toggle && nav) {
    var set = function (open) {
      toggle.setAttribute('aria-expanded', String(open));
      nav.classList.toggle('is-open', open);
    };
    toggle.hidden = false;
    toggle.addEventListener('click', function () { set(toggle.getAttribute('aria-expanded') !== 'true'); });
    nav.addEventListener('click', function (e) { if (e.target.closest('a')) set(false); });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && toggle.getAttribute('aria-expanded') === 'true') { set(false); toggle.focus(); }
    });
  }
  document.querySelectorAll('[data-soliton-contact]').forEach(function (form) {
    var status = form.querySelector('.form-status');
    var button = form.querySelector('button[type=submit]');
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      button.disabled = true;
      status.textContent = '';
      fetch(form.action, { method: 'POST', headers: { Accept: 'application/json' }, body: new URLSearchParams(new FormData(form)) })
        .then(function (r) { return r.json().then(function (b) { if (!r.ok) throw { shown: b.error }; }); })
        .then(function () {
          form.reset();
          status.textContent = 'Danke, Ihre Nachricht ist angekommen. Die Antwort kommt per E-Mail.';
        })
        .catch(function (err) {
          status.textContent = err.shown || 'Die Nachricht konnte nicht gesendet werden. Bitte prüfen Sie Ihre Verbindung und senden Sie sie erneut.';
        })
        .then(function () { button.disabled = false; });
    });
  });
}());
