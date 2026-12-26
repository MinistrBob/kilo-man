#!/bin/sh
# Точка входа панели kilo-man: собирает конфигурацию Angie (deploy/entry.conf.in) и запускает её.
# Пароль владельца хранится один раз — в web.passwd; Angie получает от него только crypt-хэш.
set -eu

: "${KILO_MAN_WEB_HOST:?}" "${KILO_MAN_WEB_USER:?}"

case "$KILO_MAN_WEB_HOST" in
	'' | *[!A-Za-z0-9.-]*) echo "entry: недопустимое значение KILO_MAN_WEB_HOST" >&2; exit 1 ;;
esac
case "$KILO_MAN_WEB_USER" in
	'' | *[!A-Za-z0-9_.@-]*) echo "entry: недопустимое значение KILO_MAN_WEB_USER" >&2; exit 1 ;;
esac

# cryptpw читает пароль из stdin: в аргументах команды его нет.
hash="$(cryptpw -m sha512 < /run/kilo-man/web.passwd)"
case "$hash" in
	'$6$'*) ;;
	*) echo "entry: не вычислен хэш пароля" >&2; exit 1 ;;
esac

umask 077
sed -e "s|@HOST@|$KILO_MAN_WEB_HOST|" /etc/kilo-man/kilo-man.conf.in > /etc/angie/http.d/kilo-man.conf

# Файл паролей читает рабочий процесс Angie от учётной записи angie.
printf '%s:%s\n' "$KILO_MAN_WEB_USER" "$hash" > /run/kilo-man/htpasswd
unset hash
chown angie:angie /run/kilo-man/htpasswd
chmod 600 /run/kilo-man/htpasswd

rm -f /etc/angie/http.d/default.conf

angie -t
exec angie -g 'daemon off;'
