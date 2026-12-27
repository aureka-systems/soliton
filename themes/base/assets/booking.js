/*
 * Terminbuchung. Auf Soliton-Seiten automatisch aktiv. Auf fremden Seiten:
 *   <link rel="stylesheet" href="https://KUNDE/assets/booking.css">
 *   <div data-soliton-booking data-api="https://KUNDE"></div>
 *   <script src="https://KUNDE/assets/booking.js" defer></script>
 * Die fremde Adresse muss in booking.embedOrigins stehen.
 */
(function () {
  'use strict';
  function el(tag, props) {
    var n = document.createElement(tag);
    Object.keys(props || {}).forEach(function (k) {
      if (k === 'text') n.textContent = props[k];
      else if (k === 'on') Object.keys(props.on).forEach(function (e) { n.addEventListener(e, props.on[e]); });
      else if (k in n && k !== 'list') n[k] = props[k];
      else n.setAttribute(k, props[k]);
    });
    for (var i = 2; i < arguments.length; i++) if (arguments[i]) n.append(arguments[i]);
    return n;
  }
  function pad(n) { return (n < 10 ? '0' : '') + n; }
  function iso(d) { return d.getUTCFullYear() + '-' + pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate()); }
  var count = 0;

  function mount(root) {
    var api = (root.dataset.api || '').replace(/\/$/, '') + '/api/booking';
    var uid = 'fb' + (++count) + '-';
    var fallback = Array.prototype.slice.call(root.childNodes);
    var info, service, month, first, today, days = {}, day, slot, ticket = 0;
    var kept = {};
    var status = el('p', { className: 'form-status', role: 'status' });
    var calendar = el('div'), times = el('div'), formBox = el('div');

    function get(url) {
      return fetch(url).then(function (r) { if (!r.ok) throw new Error(r.status); return r.json(); });
    }
    function giveUp() {
      root.replaceChildren.apply(root, [el('p', { text: 'Die Terminübersicht ist gerade nicht erreichbar.' })].concat(fallback));
    }
    function say(date, opts) { // Kalendertage sind reine Daten, daher UTC
      return new Intl.DateTimeFormat(info.lang, Object.assign({ timeZone: 'UTC' }, opts)).format(date);
    }
    function clock(s) {
      return new Intl.DateTimeFormat(info.lang, { timeZone: info.timezone, hour: '2-digit', minute: '2-digit' }).format(new Date(s));
    }
    function monthEnd() {
      return new Date(today.getTime() + info.maxDaysAhead * 864e5);
    }

    function load(m, search) {
      var mine = ++ticket;
      month = m; day = slot = null;
      times.replaceChildren(); formBox.replaceChildren();
      calendar.setAttribute('aria-busy', 'true');
      var n = new Date(Date.UTC(m.getUTCFullYear(), m.getUTCMonth() + 1, 0)).getUTCDate();
      return get(api + '/slots?service=' + encodeURIComponent(service.id) + '&from=' + iso(m) + '&days=' + n).then(function (r) {
        if (mine !== ticket) return;
        days = {};
        var any = false;
        r.days.forEach(function (d) { days[d.date] = d.slots; any = any || d.slots.length; });
        var next = new Date(Date.UTC(m.getUTCFullYear(), m.getUTCMonth() + 1, 1));
        if (!any && search && next <= monthEnd()) return load(next, true);
        calendar.removeAttribute('aria-busy');
        drawCalendar(any);
      }).catch(function () { if (mine === ticket) giveUp(); });
    }

    function drawCalendar(any) {
      var y = month.getUTCFullYear(), m = month.getUTCMonth();
      var move = function (step) { return function () {
        load(new Date(Date.UTC(y, m + step, 1)), false).then(function () {
          var b = calendar.querySelectorAll('.fb-month button')[step < 0 ? 0 : 1];
          if (b) (b.disabled ? calendar.querySelectorAll('.fb-month button')[step < 0 ? 1 : 0] : b).focus();
        });
      }; };
      var head = el('div', { className: 'fb-month' },
        el('button', { type: 'button', 'aria-label': 'Voriger Monat', text: '←', disabled: month <= first, on: { click: move(-1) } }),
        el('strong', { text: say(month, { month: 'long', year: 'numeric' }), 'aria-live': 'polite' }),
        el('button', { type: 'button', 'aria-label': 'Nächster Monat', text: '→', disabled: new Date(Date.UTC(y, m + 1, 1)) > monthEnd(), on: { click: move(1) } }));
      var tr = el('tr');
      for (var i = 0; i < 7; i++) { // 1. Jänner 2024 war ein Montag
        var wd = new Date(Date.UTC(2024, 0, 1 + i));
        tr.append(el('th', { scope: 'col', abbr: say(wd, { weekday: 'long' }), text: say(wd, { weekday: 'short' }) }));
      }
      var body = el('tbody'), row = el('tr');
      var lead = (month.getUTCDay() + 6) % 7;
      for (i = 0; i < lead; i++) row.append(el('td'));
      for (var d = new Date(month); d.getUTCMonth() === m; d = new Date(d.getTime() + 864e5)) {
        if (row.children.length === 7) { body.append(row); row = el('tr'); }
        row.append(dayCell(d));
      }
      while (row.children.length < 7) row.append(el('td'));
      body.append(row);
      calendar.replaceChildren(el('fieldset', {}, el('legend', { text: 'Tag wählen' }), head,
        el('table', { className: 'fb-days' }, el('thead', {}, tr), body)));
      if (!any) calendar.append(el('p', { className: 'hint', text: 'In diesem Monat ist nichts mehr frei.' }));
    }

    function dayCell(d) {
      var key = iso(d), free = (days[key] || []).length;
      if (!free) return el('td', {}, el('span', { text: d.getUTCDate() }));
      return el('td', {}, el('button', {
        type: 'button', text: d.getUTCDate(), 'aria-pressed': 'false',
        'aria-label': say(d, { weekday: 'long', day: 'numeric', month: 'long' }) + ', ' + free + (free === 1 ? ' Zeit frei' : ' Zeiten frei'),
        on: { click: function (e) { press(calendar, e.currentTarget); day = d; slot = null; formBox.replaceChildren(); drawTimes(days[key]); } }
      }));
    }

    function press(box, button) {
      box.querySelectorAll('[aria-pressed=true]').forEach(function (b) { b.setAttribute('aria-pressed', 'false'); });
      button.setAttribute('aria-pressed', 'true');
      status.textContent = '';
    }

    function drawTimes(list) {
      var grid = el('div', { className: 'fb-times' });
      list.forEach(function (s) {
        grid.append(el('button', { type: 'button', text: clock(s), 'aria-pressed': 'false', on: { click: function (e) {
          press(times, e.currentTarget); slot = s; drawForm();
        } } }));
      });
      times.replaceChildren(el('fieldset', {}, el('legend', { text: 'Uhrzeit am ' + say(day, { weekday: 'long', day: 'numeric', month: 'long' }) }), grid));
    }

    function field(name, label, props, optional) {
      var tag = name === 'note' ? 'textarea' : 'input';
      var input = el(tag, Object.assign({ id: uid + name, name: name, value: kept[name] || '', required: !optional }, props));
      input.addEventListener('input', function () { kept[name] = input.value; });
      return el('div', { className: 'field' }, el('label', { htmlFor: uid + name, text: label + (optional ? ' (optional)' : '') }), input);
    }

    function drawForm() {
      var button = el('button', { type: 'submit', className: 'button', text: info.mode === 'auto' ? 'Termin buchen' : 'Termin anfragen' });
      var form = el('form', { className: 'fb-form', on: { submit: function (e) { e.preventDefault(); send(form, button); } } },
        el('p', { className: 'fb-summary', text: service.title + ', ' + say(day, { weekday: 'long', day: 'numeric', month: 'long' }) + ', ' + clock(slot) + ' Uhr' }),
        field('name', 'Name', { autocomplete: 'name', maxLength: 120 }),
        field('email', 'E-Mail', { type: 'email', autocomplete: 'email', maxLength: 254 }),
        field('phone', 'Telefon', { type: 'tel', autocomplete: 'tel', maxLength: 40 }, true),
        field('note', 'Nachricht', { rows: 3, maxLength: 1000 }, true),
        el('div', { className: 'fb-trap', 'aria-hidden': 'true' }, el('label', { htmlFor: uid + 'website', text: 'Bitte leer lassen' }), el('input', { id: uid + 'website', name: 'website', tabIndex: -1, autocomplete: 'off' })),
        el('p', { className: 'hint' }, 'Ihre Angaben werden nur für diesen Termin verwendet. ', el('a', { href: root.dataset.api ? info.privacyUrl : '/datenschutz.html', text: 'Datenschutz' })),
        button);
      formBox.replaceChildren(form);
    }

    function send(form, button) {
      var body = { service: service.id, start: slot };
      new FormData(form).forEach(function (v, k) { body[k] = v; });
      button.disabled = true;
      status.textContent = '';
      fetch(api, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
        .then(function (r) { return r.json().then(function (b) { return { code: r.status, body: b }; }); })
        .then(function (r) {
          if (r.code === 201) return done(r.body);
          if (r.code === 409) load(month, false); // Platz ist weg: Übersicht neu laden, Eingaben behalten
          button.disabled = false;
          status.textContent = r.body.error;
        })
        .catch(function () {
          button.disabled = false;
          status.textContent = 'Keine Verbindung. Bitte senden Sie die Anfrage erneut.';
        });
    }

    function done(b) {
      var ok = b.status === 'confirmed';
      var box = el('div', { className: 'fb-done', tabIndex: -1 },
        el('p', {}, el('strong', { text: ok ? 'Ihr Termin ist gebucht.' : 'Ihre Anfrage ist angekommen.' })),
        el('p', { text: service.title + (b.text ? ', ' + b.text : '') }),
        el('p', { text: ok ? 'Die Bestätigung mit Kalendereintrag kommt per E-Mail.' : 'Die Zeit ist für Sie reserviert. Sobald sie bestätigt ist, bekommen Sie eine E-Mail.' }));
      root.replaceChildren(box);
      box.focus();
    }

    get(api + '/services').then(function (r) {
      info = r;
      var now = new Date();
      today = new Date(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()));
      first = new Date(Date.UTC(now.getFullYear(), now.getMonth(), 1));
      var list = el('fieldset', {}, el('legend', { text: info.services.length > 1 ? 'Was möchten Sie buchen?' : 'Termin' }));
      info.services.forEach(function (s, i) {
        list.append(el('label', { className: 'fb-service' },
          el('input', { type: 'radio', name: uid + 'service', checked: i === 0, on: { change: function () { service = s; status.textContent = ''; load(first, true); } } }),
          el('span', { text: s.title }),
          el('span', { className: 'fb-meta', text: s.minutes + ' min' + (s.price ? ' · ' + s.price : '') }),
          s.text ? el('small', { text: s.text }) : null));
      });
      service = info.services[0];
      root.replaceChildren(list, calendar, times, formBox, status);
      return load(first, true);
    }).catch(giveUp);
  }
  document.querySelectorAll('[data-soliton-booking]').forEach(mount);
}());
