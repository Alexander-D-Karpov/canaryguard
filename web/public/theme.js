// Тема: выбор человека, а без него системная. Отдельным файлом, а не строкой в
// странице: так работает строгая Content-Security-Policy.
;(function () {
  var saved = null
  try {
    saved = localStorage.getItem('theme')
  } catch (e) {
    // хранилище бывает закрыто, тогда просто системная тема
  }
  var dark = saved ? saved === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches
  document.documentElement.dataset.theme = dark ? 'dark' : 'light'
})()
