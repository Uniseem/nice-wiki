// 首屏前套上明暗主题，避免先白后黑的闪烁。
(function () {
  try {
    var theme = localStorage.getItem('nw-theme') || localStorage.getItem('heroui-theme') || 'system';
    if (theme === 'system') theme = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
    var root = document.documentElement;
    root.classList.remove('light', 'dark');
    root.classList.add(theme);
    root.setAttribute('data-theme', theme);
    root.style.colorScheme = theme;
    root.style.backgroundColor = theme === 'dark' ? '#1f1f1f' : '#fafafa';
  } catch (e) { /* 存储不可用时保持浏览器默认 */ }
})();
