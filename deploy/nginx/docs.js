// Кто уже вошёл в интерфейс, может пробовать методы сразу: cookie уходит сама.
window.onload = function () {
  window.SwaggerUIBundle({ url: 'canaryguard.yaml', dom_id: '#api', deepLinking: true, persistAuthorization: false })
}
