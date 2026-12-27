FROM node:24-alpine AS build
WORKDIR /src
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-fund --no-audit
COPY web/ ./
RUN npm run build

FROM nginx:1.30-alpine
COPY deploy/nginx/canaryguard.conf /etc/nginx/conf.d/default.conf
COPY --from=build /src/dist /usr/share/nginx/html
COPY --from=build /src/node_modules/swagger-ui-dist/swagger-ui.css /src/node_modules/swagger-ui-dist/swagger-ui-bundle.js /usr/share/nginx/html/docs/
COPY deploy/nginx/docs.html /usr/share/nginx/html/docs/index.html
COPY deploy/nginx/docs.js /usr/share/nginx/html/docs/docs.js
COPY api/gen/openapi/canaryguard.yaml /usr/share/nginx/html/docs/canaryguard.yaml
HEALTHCHECK --interval=5s --timeout=3s --start-period=5s CMD wget -qO- http://127.0.0.1/healthz || exit 1
