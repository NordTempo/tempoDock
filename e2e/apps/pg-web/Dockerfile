# A tiny web app with psql in its image, for pre-deploy migrations and
# one-off commands: busybox httpd serves "web $APP_VERSION" on 8080, and
# /cgi-bin/add writes a row.
FROM postgres:17-alpine
RUN apk add --no-cache busybox-extras
COPY add /srv/add
CMD ["sh", "-c", "mkdir -p /tmp/www/cgi-bin && cp /srv/add /tmp/www/cgi-bin/add && echo \"web ${APP_VERSION:-v0}\" > /tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"]
