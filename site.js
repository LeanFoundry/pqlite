(function () {
  var root = document.documentElement;
  var body = document.body;

  /* Theme: Auto -> Light -> Dark, remembered in localStorage. */
  var btn = document.querySelector('.theme');
  var metas = document.querySelectorAll('meta[name="theme-color"]');
  var BG = { light: metas[0] && metas[0].dataset.auto, dark: metas[1] && metas[1].dataset.auto };
  var ORDER = ['auto', 'light', 'dark'];
  var LABEL = { auto: 'Auto', light: 'Light', dark: 'Dark' };
  function current() {
    var t = root.dataset.theme;
    return t === 'light' || t === 'dark' ? t : 'auto';
  }
  function paint(state) {
    btn.querySelector('.theme-label').textContent = LABEL[state];
    for (var i = 0; i < metas.length; i++) {
      metas[i].setAttribute('content', state === 'auto' ? metas[i].dataset.auto : BG[state]);
    }
  }
  if (btn) {
    btn.hidden = false;
    paint(current());
    btn.addEventListener('click', function () {
      var next = ORDER[(ORDER.indexOf(current()) + 1) % ORDER.length];
      if (next === 'auto') delete root.dataset.theme;
      else root.dataset.theme = next;
      try {
        if (next === 'auto') localStorage.removeItem('pqlite-theme');
        else localStorage.setItem('pqlite-theme', next);
      } catch (e) {}
      paint(next);
    });
  }

  /* Left nav: open on wide screens, closed on narrow ones. */
  var toggle = document.querySelector('.navtoggle');
  var wide = window.matchMedia('(min-width:1100px)');
  function isOpen() { return wide.matches ? !body.classList.contains('nav-closed') : body.classList.contains('nav-open'); }
  function sync() { if (toggle) toggle.setAttribute('aria-expanded', String(isOpen())); }
  if (toggle) {
    toggle.addEventListener('click', function () {
      if (wide.matches) body.classList.toggle('nav-closed');
      else body.classList.toggle('nav-open');
      sync();
    });
    wide.addEventListener('change', function () { body.classList.remove('nav-open'); sync(); });
    document.querySelectorAll('.side a').forEach(function (a) {
      a.addEventListener('click', function () { if (!wide.matches) { body.classList.remove('nav-open'); sync(); } });
    });
    sync();
  }

  /* Highlight the section in view. */
  var links = document.querySelectorAll('.side .sections a');
  if (links.length && 'IntersectionObserver' in window) {
    var byId = {};
    links.forEach(function (a) { byId[a.getAttribute('href').slice(1)] = a; });
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (e) {
        if (!e.isIntersecting) return;
        links.forEach(function (a) { a.classList.remove('on'); });
        var a = byId[e.target.id];
        if (a) a.classList.add('on');
      });
    }, { rootMargin: '-20% 0px -70% 0px' });
    Object.keys(byId).forEach(function (id) { var s = document.getElementById(id); if (s) io.observe(s); });
  }

  /* Chart tooltips: hover or keyboard focus on a bar row. */
  document.querySelectorAll('.chart').forEach(function (chart) {
    var tip = document.createElement('div');
    tip.className = 'tip';
    tip.hidden = true;
    tip.setAttribute('role', 'tooltip');
    chart.appendChild(tip);
    function show(track, x, y) {
      tip.innerHTML = '';
      var b = document.createElement('b');
      b.textContent = track.dataset.name + ': ' + track.dataset.size;
      tip.appendChild(b);
      tip.appendChild(document.createTextNode(track.dataset.how));
      tip.hidden = false;
      var cr = chart.getBoundingClientRect();
      var left = Math.min(x - cr.left + 14, cr.width - tip.offsetWidth - 8);
      tip.style.left = Math.max(8, left) + 'px';
      tip.style.top = (y - cr.top + 16) + 'px';
    }
    chart.querySelectorAll('.track').forEach(function (t) {
      t.addEventListener('mousemove', function (e) { show(t, e.clientX, e.clientY); });
      t.addEventListener('mouseleave', function () { tip.hidden = true; });
      t.addEventListener('focus', function () { var r = t.getBoundingClientRect(); show(t, r.left + 40, r.top + r.height / 2); });
      t.addEventListener('blur', function () { tip.hidden = true; });
    });
  });
})();
