FROM nginx:1.28-alpine
COPY deploy/gateway/workbench.conf /etc/nginx/conf.d/default.conf
COPY internal/workbenchui/static/ /usr/share/nginx/html/workbench/
