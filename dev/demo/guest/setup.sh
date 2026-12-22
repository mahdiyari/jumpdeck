#!/bin/sh
# First boot of a demo VM, as root: tools, a clean shell for dev, and the work this host does.
set -eux
name=$1
seed=$(dirname "$0")
home=/home/dev

install_pkgs() {
  for _ in 1 2 3 4 5; do
    if command -v apt-get; then apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -qy "$@" && return
    elif command -v apk; then apk add "$@" && return
    else dnf install -qy "$@" && return; fi
    sleep 5
  done
  return 1
}

# service NAME USER COMMAND: runs COMMAND now and on every boot (systemd hosts).
service() {
  cat > "/etc/systemd/system/$1.service" <<EOF
[Unit]
After=network-online.target postgresql.service
Wants=network-online.target
[Service]
User=$2
ExecStart=$3
Restart=always
RestartSec=5
[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now "$1"
}

if command -v apk; then
  sed -i 's/^#\s*\(.*\/community\)$/\1/' /etc/apk/repositories
fi
[ "$name" != poseidon ] || install_pkgs epel-release
install_pkgs bash btop fastfetch vim git curl

sed -i '/^dev:/s|[^:]*$|/bin/bash|' /etc/passwd
mkdir -p $home/.config/btop
echo 'theme_background = False' > $home/.config/btop/btop.conf
touch $home/.hushlogin
cat >> $home/.bashrc <<'EOF'
PS1='\[\e[1;33m\]\h\[\e[0m\] \[\e[1;34m\]\w\[\e[0m\] \$ '
alias ls='ls --color=auto' ll='ls -lah --color=auto'
EOF

case $name in
olympus)
  cat > $home/hosts.md <<'EOF'
# Olympus

| Host     | Does                               |
|----------|------------------------------------|
| zeus     | shop API                           |
| athena   | CI builds                          |
| hermes   | web proxy                          |
| poseidon | PostgreSQL                         |
| hades    | backups, reachable only from here  |
EOF
  ;;
zeus)
  mkdir $home/shop
  cp "$seed/shop-api" "$seed/README.md" $home/shop
  chmod +x $home/shop/shop-api
  printf '[shop]\nport = 8080\nworkers = 2\ndatabase = poseidon.lan\n' > $home/shop/shop.ini
  git -C $home/shop init -qb main
  git -C $home/shop add .
  git -C $home/shop -c user.name=dev -c user.email=dev@zeus.lan commit -qm 'Serve products and checkout'
  service shop-api dev $home/shop/shop-api
  ;;
athena)
  install_pkgs gcc make
  mkdir $home/ci
  cp "$seed/ci-runner" $home/ci
  chmod +x $home/ci/ci-runner
  git clone -q --depth 1 -b v5.4.7 https://github.com/lua/lua $home/ci/lua
  install $home/ci/ci-runner /usr/local/bin/ci-runner
  service ci-runner dev /usr/local/bin/ci-runner
  ;;
hermes)
  install_pkgs nginx
  cp "$seed/shop.conf" /etc/nginx/http.d/default.conf
  chmod 755 /var/log/nginx
  ln -s /var/log/nginx $home/logs
  rc-update add nginx default
  rc-service nginx start
  ;;
poseidon)
  install_pkgs postgresql-server postgresql-contrib
  postgresql-setup --initdb
  printf 'shared_buffers = 900MB\nshared_preload_libraries = pg_prewarm\n' >> /var/lib/pgsql/data/postgresql.conf
  systemctl enable --now postgresql
  cd /
  runuser -u postgres -- createuser -s dev
  runuser -u postgres -- createdb -O dev shop
  runuser -u dev -- pgbench -qi -s 40 shop
  runuser -u dev -- psql -qc 'create extension pg_prewarm' -c "select pg_prewarm('pgbench_accounts')" shop
  mkdir $home/queries
  echo 'select bid, count(*), sum(abalance) from pgbench_accounts group by bid order by 3 desc limit 10;' > $home/queries/top-branches.sql
  # Mostly reads: writes would wear the disk of the machine running the demo.
  service shop-load dev '/usr/bin/pgbench -n -c 8 -R 150 -T 31536000 -b select-only@12 -b simple-update@1 shop'
  ;;
hades)
  mkdir /srv/backups
  chown dev: /srv/backups
  ln -s /srv/backups $home/backups
  install "$seed/backup" /usr/local/bin/backup
  service backup dev /usr/local/bin/backup
  ;;
esac

chown -R dev: $home
sync # stopping the container cuts the power
