try {
  var pref = localStorage.getItem('hm_theme');
  var isLight;
  if (pref === 'light') {
    isLight = true;
  } else if (pref === 'dark') {
    isLight = false;
  } else {
    isLight = Boolean(window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches);
  }
  var root = document.documentElement;
  root.classList.toggle('light', isLight);
  root.classList.toggle('dark', !isLight);
  root.setAttribute('data-theme', isLight ? 'light' : 'dark');
  root.style.colorScheme = isLight ? 'light' : 'dark';
  var color = isLight ? '#F3F6FA' : '#091523';
  var metas = document.querySelectorAll('meta[name="theme-color"]');
  for (var i = 0; i < metas.length; i++) {
    metas[i].setAttribute('content', color);
  }
} catch (e) {}
