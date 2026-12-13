# Установка SNX на Ubuntu

SNX рассчитан на один Linux-хост, одного владельца и доверенную LAN. Доступ к TCP-порту API даёт
чтение исходников, выполнение команд и удаление стендов. Выдавайте доступ только адресу своего MacBook.
В HTTP, MCP и Git нет аутентификации и шифрования. Закрепите адреса хоста и MacBook в DHCP, исключите
проброс портов на маршрутизаторе и используйте только свои образы, репозитории и хуки.

## 1. Подготовить хост

Команды для Ubuntu 24.04 amd64 выполняются от `root` на хосте. Начните из корня локальной копии репозитория SNX.
Можно использовать машину с установленным Docker и Incus. Для SNX создаются отдельные пул, профиль, мост и правила.

| Параметр | Пример | Где поменять |
| --- | --- | --- |
| IP хоста и API | `192.168.88.68:8080` | `deploy/snx.json`, `deploy/host/bridge.nft`, адрес клиента |
| IP MacBook | `192.168.88.42` | `deploy/host/bridge.nft` |
| Интерфейс хоста в LAN | `wlp6s0` | `deploy/host/bridge.nft`, `deploy/host/snx-bridge` |
| Мост и подсеть | `snxbr0`, `10.232.61.0/24`, шлюз `10.232.61.1` | Команды Incus, два файла firewall, `deploy/snx.json` |
| Публикации | TCP/UDP `31100–31999` | `deploy/host/bridge.nft`, `deploy/snx.json` |
| Пул и профиль | `snxpool`, `snx` | Команды Incus, `deploy/snx.json` |
| PCI NVIDIA | `0000:03:00.0` или `""` | Команды для GPU, `deploy/snx.json` |

Уточните текущий адрес MacBook через `ipconfig getifaddr en0` либо сетевые настройки macOS.
Подберите подсеть, которая свободна на хосте, в LAN, VPN, Incus и Docker. Учитывайте маршруты,
охватывающие диапазон целиком, например `10.0.0.0/8`.

```bash
ip -br -4 addr
ip -4 route show table all
df -h / /var/lib
free -h
ss -H -lnutp '( sport = :8080 or ( sport >= :31100 and sport <= :31999 ) )'
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l
apt-get update
apt-get install --no-install-recommends incus dnsmasq-base nftables iptables jq pciutils ripgrep \
    git curl build-essential ca-certificates
incus version
incus network list
incus storage list
incus profile list
if command -v docker >/dev/null; then
    docker network ls -q | xargs -r docker network inspect --format '{{.Name}} {{json .IPAM.Config}}'
fi
```

Список слушателей для выбранных портов должен быть пуст, включая сокеты на wildcard. `incus admin init`
здесь не требуется. На хосте нужны место для отдельной файловой системы и свободное место под систему.
Пример выделяет 128 GiB при запасе более 200 GiB перед созданием файла.

## 2. Создать пул с квотами

Выполните один раз для нового пула. Проверьте, что имена `snxpool` и `snx` в Incus свободны.
Если меняете путь монтирования, обновите `Where`, имя mount unit и зависимость Incus в следующем разделе.

```bash
(
    set -euo pipefail
    umask 077
    img=/var/lib/snxpool.ext4
    for dest in "$img" /srv/snxpool /etc/systemd/system/srv-snxpool.mount; do
        if test -e "$dest" || test -L "$dest"; then
            printf 'Already exists: %s\n' "$dest" >&2
            exit 1
        fi
    done
    test "$(df -B1 --output=avail /var/lib | tail -1)" -gt $((200 * 1024**3))
    mkdir /srv/snxpool
    set -o noclobber
    : > "$img"
    set +o noclobber
    fallocate -l 128G "$img"
    mkfs.ext4 -q -O project,quota -m 0 -E nodiscard,quotatype=prjquota "$img"
    install -m 644 deploy/host/srv-snxpool.mount /etc/systemd/system/srv-snxpool.mount
    umask 022
    systemctl daemon-reload
    systemctl start srv-snxpool.mount
    findmnt /srv/snxpool -o TARGET,SOURCE,FSTYPE,OPTIONS
    mkdir -m 711 /srv/snxpool/data
    incus storage create snxpool dir source=/srv/snxpool/data
    incus profile create snx
    incus storage info snxpool
    incus profile show snx
)
```

У `findmnt` ожидаются `ext4` и `prjquota`. Профиль `snx` пустой. Демон задаёт устройства root и eth0
при создании стенда. Root, рабочие копии и собственные данные Docker учитываются в одной квоте.

## 3. Изолировать сеть стендов

Скопируйте шаблоны [nftables](../deploy/host/bridge.nft) и [сценария запуска](../deploy/host/snx-bridge)
во временный каталог, подставьте свои адреса и интерфейс, затем установите файлы по командам ниже.
В примере разрешены DHCP и DNS к мосту, HTTPS к публичным адресам и обратный трафик этих соединений.
Доступ к хосту, API, домашним подсетям, DNAT и прямой трафик между стендами закрыты.
Если в вашей LAN есть публично маршрутизируемые диапазоны, добавьте их к запрещённым назначениям.
К портам SNX на IP хоста допускаются MacBook с LAN-интерфейса и сам хост через `lo`.
Ручной `host_port` задавайте в защищённом диапазоне либо сначала добавьте его в политику входа.

Правила nftables живут в таблице `inet snx`. Сценарий добавляет только два точечных разрешения в `iptables FORWARD`
для хоста с Docker и политикой `DROP`. Остальные таблицы и политика хоста сохраняются.
При отдельном менеджере firewall проверьте, что его цепочки допускают нужные DHCP, DNS и HTTPS,
а существующие правила DNAT не направляют трафик в подсеть стендов.

```bash
network_files=$(mktemp -d)
cp deploy/host/{bridge.nft,snx-bridge} "$network_files/"
# Перед установкой проверьте значения в обоих файлах.
${EDITOR:-vi} "$network_files/bridge.nft" "$network_files/snx-bridge"
nft -c -f "$network_files/bridge.nft"
```

Устанавливайте файлы только после проверки свободного имени моста, таблицы `inet snx` и перечисленных путей.
`nft list table inet snx` на новой установке должен сообщить, что таблица отсутствует.

```bash
(
    set -eu
    if nft list table inet snx 2>/dev/null || ip link show snxbr0 2>/dev/null; then
        printf 'SNX firewall table or bridge already exists\n'
        exit 1
    fi
    for dest in /etc/snx/bridge.nft /usr/local/sbin/snx-bridge \
      /etc/systemd/system/snx-bridge.service /etc/systemd/system/incus.service.d/snx.conf; do
        test ! -e "$dest" || { printf 'Already exists: %s\n' "$dest"; exit 1; }
    done
    install -d -m 755 /etc/snx /etc/systemd/system/incus.service.d
    install -m 644 "$network_files/bridge.nft" /etc/snx/bridge.nft
    install -m 755 "$network_files/snx-bridge" /usr/local/sbin/snx-bridge
    install -m 644 deploy/host/snx-bridge.service /etc/systemd/system/snx-bridge.service
    install -m 644 deploy/host/incus-snx.conf /etc/systemd/system/incus.service.d/snx.conf
    systemctl daemon-reload
    systemctl start snx-bridge.service
    incus network create snxbr0 ipv4.address=10.232.61.1/24 ipv4.nat=true ipv6.address=none
    incus network show snxbr0
    nft list table inet snx
    iptables -S FORWARD
    systemctl show incus -p Requires -p After
    systemctl is-active srv-snxpool.mount snx-bridge incus
)
```

Incus стартует после монтирования пула и установки правил, `snx.service` — после Incus и firewall.
У устройств eth0 в стендах `security.port_isolation=true`. Публикация через Incus `proxy` использует
сокет хоста и `nat=false`. Прямого входа LAN на IP стенда нет.

## 4. Подготовить `ubuntu-base`

Выберите свободные имена `snx-source`, `snx-build`, `ubuntu-base` и `ubuntu-docker`.
Образ с внешнего сервера загружает владелец, затем работает с локальными приватными образами.

```bash
incus image copy images:ubuntu/24.04 local: --alias snx-source
incus init snx-source snx-build --profile snx --storage snxpool --network snxbr0 \
  -c security.nesting=true -c security.privileged=false -c security.guestapi=false \
  -c boot.autostart=false -c limits.cpu=4 -c limits.memory=8GiB \
  -c limits.memory.enforce=hard -c limits.memory.swap=false </dev/null
incus config device set snx-build root size=32GiB
incus config device set snx-build eth0 security.port_isolation=true name=eth0
incus config show snx-build --expanded
incus query /1.0/storage-pools/snxpool/volumes/container/snx-build/state | jq -e '.usage.total == 34359738368'
incus start snx-build
incus exec snx-build -- bash -se <<'GUEST'
set -o pipefail
export DEBIAN_FRONTEND=noninteractive
for sources in /etc/apt/sources.list /etc/apt/sources.list.d/*.sources /etc/apt/sources.list.d/*.list; do
    if test -f "$sources"; then sed -i 's|http://|https://|g' "$sources"; fi
done
apt-get -o Acquire::Retries=2 -o APT::Update::Error-Mode=any update
apt-get -y --no-install-recommends install ca-certificates curl git python3 util-linux
test -x "$(git --exec-path)/git-http-backend"
command -v flock
curl --max-time 10 -fsSL https://example.com/ -o /dev/null
install -d /etc/snx/hooks
apt-get clean
truncate -s0 /etc/machine-id
GUEST
incus stop snx-build
incus publish snx-build --alias ubuntu-base
incus image info ubuntu-base
```

SNX устанавливает `hooks/pre-receive` в bare-репозитории стенда. Проектные хуки образа
размещайте отдельно в `/etc/snx/hooks`. Исполняемый `post-create` запускается после создания стенда,
`post-checkout` — на каждой новой ревизии, `post-init` — после первой успешной доставки.
SNX передаёт `SNX_ID`, `SNX_WORKSPACE` и `SNX_SHA`, когда уже есть ревизия. Если хук запускает сервисы,
подготовьте данные вне checkout и учитывайте смену `/workspace` на каталог новой ревизии.
У копии самого репозитория SNX отдельный локальный хук проверки контракта, настройка приведена ниже.

## 5. Подготовить `ubuntu-docker`

Каждый стенд содержит собственную службу Docker и данные. Вложенный Docker использует `--network host`
или `network_mode: host` в Compose. Это сеть самого LXC. Для публикации сервисов используйте SNX.

Для GPU сначала установите поддерживаемый драйвер NVIDIA на хосте, например через `ubuntu-drivers list`
и `ubuntu-drivers install`. Если драйвер требует перезагрузки, запланируйте её до запуска стендов.
[Руководство Ubuntu по драйверам NVIDIA](https://documentation.ubuntu.com/server/how-to/graphics/install-nvidia-drivers/)

В руководстве NVIDIA Container Toolkit выполните шаги добавления репозитория apt и установки пакетов.
Для Docker хоста дополнительная настройка runtime не требуется. Проверьте версии `nvidia-ctk` и `nvidia-cdi-hook`.
[Установка NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html)

Подставьте адрес из `lspci -D`, он используется Incus и в `gpu_pci`.

```bash
nvidia-smi --query-gpu=name,pci.bus_id,driver_version --format=csv
nvidia-ctk --version
command -v nvidia-cdi-hook
lspci -D | rg -i nvidia
incus config device add snx-build gpu gpu gputype=physical pci=0000:03:00.0
```

Для CPU-варианта пропустите команды из блока выше, раздел про CDI и тест GPU.
В `/etc/snx/snx.json` укажите `"gpu_pci": ""`, а `defaults.gpu` оставьте `false`.

```bash
incus start snx-build
incus exec snx-build -- bash -se <<'GUEST'
set -o pipefail
export DEBIAN_FRONTEND=noninteractive
timeout 45 bash -c 'until getent ahostsv4 archive.ubuntu.com >/dev/null; do sleep 1; done'
apt-get -y --no-install-recommends install libegl1 libgl1 libgles2
mkdir -p /etc/docker
cat >/etc/docker/daemon.json <<'JSON'
{"bridge":"none","iptables":false,"ip6tables":false,"ip-forward":false,"ip-masq":false,"features":{"cdi":true}}
JSON
apt-get -y --no-install-recommends install docker.io docker-compose-v2
apt-get clean
systemctl enable --now docker
docker version --format '{{.Server.Version}}'
docker compose version
GUEST
```

### CDI для NVIDIA

Следующие команды рассчитаны на совместимый Ubuntu 24.04 amd64 внутри LXC и на хосте.
Копируются утилиты Toolkit и пользовательские библиотеки текущего драйвера.
После смены драйвера пересоберите GPU-образ с новым набором библиотек.

```bash
(
    set -eo pipefail
    driver=$(nvidia-smi --query-gpu=driver_version --format=csv,noheader | head -1)
    cd /
    tar cf - usr/bin/{nvidia-ctk,nvidia-cdi-hook,nvidia-smi} \
      usr/share/glvnd/egl_vendor.d/10_nvidia.json \
      usr/lib/x86_64-linux-gnu/{libcuda,libEGL_nvidia,libGLX_nvidia,libnvidia-ml,libnvidia-eglcore,libnvidia-glcore,libnvidia-glsi,libnvidia-gpucomp,libnvidia-glvkspirv,libnvidia-allocator}.so."$driver" \
      | incus exec snx-build -- tar -C / -xf -
)
incus file push --mode=0644 deploy/host/snx-cdi.service snx-build/etc/systemd/system/snx-cdi.service
incus exec snx-build -- bash -se <<'GUEST'
ldconfig
nvidia-smi --query-gpu=name,pci.bus_id,driver_version --format=csv
nvidia-ctk --version
systemctl daemon-reload
systemctl enable --now snx-cdi.service
nvidia-ctk cdi list
GUEST
```

Служба CDI перед запуском Docker формирует `/run/cdi/nvidia.yaml` при наличии `/dev/nvidiactl`.
Для Docker-команд используйте `--device nvidia.com/gpu=all`. Гостям доступна общая видеокарта,
резервирования VRAM нет.

### Проверка Docker и публикация образа

Сценарий собирает небольшой образ `snx-python:local` из файлов внутри Ubuntu 24.04 amd64.
Можно использовать его для проверок без Docker Hub. На варианте с GPU проверьте CDI и реальный `GL_RENDERER`.
Вызовы `incus exec ... -- ... < файл` передают файл по стандартному вводу в гостя.

```bash
incus exec snx-build -- bash -s < deploy/host/build-python.sh
# Только с GPU.
incus exec snx-build -- docker run --rm --network host --device nvidia.com/gpu=all \
    snx-python:local nvidia-smi --query-gpu=name,pci.bus_id --format=csv
incus exec snx-build -- docker run --rm -i --network host --device nvidia.com/gpu=all \
    snx-python:local python3 - < deploy/host/egl-check.py
```

Ожидается имя аппаратного GPU в выводе EGL, например `NVIDIA GeForce RTX 3060/PCIe/SSE2`.
Перед публикацией уберите идентификаторы сборочного контейнера и временное устройство GPU.

```bash
incus exec snx-build -- bash -se <<'GUEST'
systemctl stop docker.socket docker.service containerd.service
if test -f /var/lib/docker/engine-id; then unlink /var/lib/docker/engine-id; fi
truncate -s0 /etc/machine-id
test ! -e /workspace
GUEST
incus stop snx-build
# Только с GPU.
incus config device remove snx-build gpu
incus publish snx-build --alias ubuntu-docker --compression none
incus image info ubuntu-docker
```

## 6. Проверить сеть и квоту до запуска демона

Используйте свободные имена `snx-net-a`, `snx-net-b` и порт `31998` внутри своего диапазона публикаций.
Чтобы проверить запуск CDI из готового образа, добавьте GPU только в `snx-net-a`, перед его запуском.

```bash
for guest in snx-net-a snx-net-b; do
    incus init ubuntu-docker "$guest" --profile snx --storage snxpool --network snxbr0 \
      -c security.nesting=true -c security.privileged=false -c security.guestapi=false \
      -c boot.autostart=false -c limits.cpu=4 -c limits.memory=8GiB \
      -c limits.memory.enforce=hard -c limits.memory.swap=false </dev/null
    incus config device set "$guest" root size=32GiB
    incus config device set "$guest" eth0 security.port_isolation=true name=eth0
    incus query "/1.0/storage-pools/snxpool/volumes/container/$guest/state" | jq -e '.usage.total == 34359738368'
done
# Только с GPU.
incus config device add snx-net-a gpu gpu gputype=physical pci=0000:03:00.0
incus start snx-net-a snx-net-b
incus list
for guest in snx-net-a snx-net-b; do
    incus exec "$guest" -- bash -se <<'GUEST'
systemctl is-active docker
docker info --format '{{.ID}}'
docker run --rm --network host snx-python:local python3 --version
curl --max-time 10 -fsSL https://example.com/ -o /dev/null
test ! -e /dev/incus/sock
test ! -e /workspace
GUEST
done
incus exec snx-net-b -- test ! -e /dev/nvidiactl
# Только с GPU.
incus exec snx-net-a -- systemctl is-active snx-cdi
incus exec snx-net-a -- docker run --rm -i --network host --device nvidia.com/gpu=all \
    snx-python:local python3 - < deploy/host/egl-check.py
```

Идентификаторы Docker должны различаться. `incus config show snx-net-a --expanded` показывает root, eth0 и GPU,
если она добавлена. Проверка публикации с хоста и с MacBook должна вернуть `snx-network-ok`.
С другого устройства LAN, не допущенного по адресу, подключение должно завершиться ошибкой по таймауту.

```bash
incus exec snx-net-a -- bash -se <<'GUEST'
mkdir /run/hello
echo snx-network-ok >/run/hello/index.html
systemd-run --unit snx-test python3 -m http.server 8000 --directory /run/hello
GUEST
incus config device add snx-net-a hello proxy \
    listen=tcp:192.168.88.68:31998 connect=tcp:127.0.0.1:8000
curl --retry 3 --retry-connrefused --max-time 4 -fsS http://192.168.88.68:31998/
incus list snx-net-a
```

Укажите адрес хоста и действующие TCP-службы на адресе моста, хоста и в LAN. Пример использует порт 22
на мосту и хосте и порт 443 на роутере. Если эти службы отсутствуют, подставьте доступные с хоста адреса и порты.
Проверка получает IPv4 соседа с `eth0`, сверяет ответы сервиса на этом адресе и через прокси, затем проверяет
соединение с каждой службой с хоста. Продолжайте только при успехе всех этих проверок.
Из `snx-net-b` ожидается таймаут для каждой цели. Отказ в соединении и ошибка маршрута прерывают проверку.

```bash
check_snx_isolation() (
    set -euo pipefail
    host=192.168.88.68
    services=(10.232.61.1:22 "$host:22" 192.168.88.1:443)
    peer=$(incus query /1.0/instances/snx-net-a/state | jq -er '
        first(.network.eth0.addresses[] | select(.family == "inet" and .scope == "global") | .address)')
    test "$(incus exec snx-net-a -- curl --max-time 3 -fsS "http://$peer:8000/")" = snx-network-ok
    test "$(curl --max-time 3 -fsS "http://$host:31998/")" = snx-network-ok
    for target in "${services[@]}"; do
        timeout 3 bash -c 'exec 3<>/dev/tcp/$1/$2' _ "${target%:*}" "${target##*:}"
    done
    if [[ -n ${1:-} ]]; then
        curl --max-time 3 -fsS "http://$host:$1/api/v1/info" >/dev/null
        services+=("$host:$1")
    fi
    incus exec snx-net-b -- python3 - "$peer:8000" "$host:31998" "${services[@]}" <<'PY'
import concurrent.futures
import socket
import sys

def blocked(target):
    host, port = target.split(':')
    try:
        socket.create_connection((host, int(port)), timeout=2).close()
    except TimeoutError:
        print('blocked', target)
        return
    raise RuntimeError('unexpected connection to ' + target)

with concurrent.futures.ThreadPoolExecutor() as pool:
    list(pool.map(blocked, sys.argv[1:]))
PY
)
check_snx_isolation
```

Проверьте флаг изоляции и квоту диска.

```bash
bridge -d link show master snxbr0
incus config device set snx-net-b root size=2GiB
incus query /1.0/storage-pools/snxpool/volumes/container/snx-net-b/state
incus exec snx-net-b -- docker run --network host --rm snx-python:local fallocate -l 800M /probe
```

Строка `bridge -d link` должна показывать `isolated on` у обоих портов. `fallocate` ожидаемо завершается
с `Disk quota exceeded`. Если размер вашего образа отличается, подберите квоту и размер пробного файла
по `.usage`, чтобы файл превысил оставшееся место. Оставьте тестовые контейнеры до проверки живого API.

## 7. Собрать и установить SNX

Установите версию Go из `go.mod` и собирайте из корня репозитория в Linux. На хост можно перенести
готовый статический бинарник той же архитектуры. [Установка Go](https://go.dev/doc/install)

Локальный хук репозитория проверяет совпадение контрактов HTTP и MCP.

```bash
git config core.hooksPath .githooks
go test ./internal/snx -run '^TestContractParity$' -count=1
go test -race ./...
CGO_ENABLED=0 go build -o /tmp/snx ./cmd/snx
go version -m /tmp/snx
```

У Ubuntu Incus локальный сокет `/var/lib/incus/unix.socket` с группой `incus-admin` и режимом `0660`.
Участники этой группы имеют административный доступ к хосту. Учётка SNX системная и без входа.
Гостям не передаются сокеты Incus и Docker хоста. Собственный `snx-file` копируется в каждый LXC.

На новой установке проверьте имена `snx` через `getent passwd snx` и `getent group snx`, а также пути
`/usr/local/bin/snx`, `/etc/snx/snx.json` и `/etc/systemd/system/snx.service`. При существующей установке
следуйте разделу об обновлении. Отредактируйте копию конфигурации перед первой установкой.

```bash
(
    set -euo pipefail
    for dest in /usr/local/bin/snx /etc/snx/snx.json /etc/systemd/system/snx.service /var/lib/snx; do
        test ! -e "$dest" || { printf 'Already exists: %s\n' "$dest"; exit 1; }
    done
    useradd --system --user-group --home-dir /var/lib/snx --shell /usr/sbin/nologin snx
    stat -c '%U:%G %a %n' /var/lib/incus/unix.socket
    cfg=$(mktemp)
    trap 'rm -- "$cfg"' EXIT
    cp deploy/snx.json "$cfg"
    ${EDITOR:-vi} "$cfg"
    install -m 755 /tmp/snx /usr/local/bin/snx
    install -o root -g snx -m 640 "$cfg" /etc/snx/snx.json
    install -m 644 deploy/snx.service /etc/systemd/system/snx.service
    systemctl daemon-reload
    systemd-analyze verify /etc/systemd/system/snx.service
    systemctl enable --now snx.service
    systemctl is-active snx
    curl -fsS http://192.168.88.68:8080/api/v1/info | jq
    curl -fsS http://192.168.88.68:8080/api/v1/images | jq
    ss -H -lnutp '( sport = :8080 )'
)
```

Система создаёт `/var/lib/snx` и назначает владельца `snx`. База SQLite находится в `state.db` этого каталога.
Запасы хоста в JSON задаются в байтах. Значения примера оставляют 4 GiB RAM и 30 GiB диска хосту.
Лимиты стенда по умолчанию составляют 4 CPU, 8 GiB RAM и 32 GiB диска. GPU выключена, TTL 24 часа.
С разрешённого MacBook проверьте `curl -fsS http://192.168.88.68:8080/api/v1/info`. На хосте в том же сеансе
Bash вызовите функцию из раздела 6 с портом работающего API. Для всех целей ожидается `blocked`.

```bash
check_snx_isolation 8080
```

Затем удалите только временные ресурсы, созданные вами в этом руководстве. Проверьте fingerprint `snx-source`
через `incus image info snx-source`, прежде чем удалять временный исходный образ.

```bash
incus config device remove snx-net-a hello
incus delete --force snx-net-a snx-net-b
incus delete snx-build
incus image delete snx-source
incus image list
incus storage info snxpool
```

## Первый стенд с MacBook

Нужны Git, curl и jq. На MacBook укажите тот же адрес, что в `listen`. Операции используют неизменяемый ID
стенда. Имя для отображения можно выбрать при создании. В примере полностью локальный Git-репозиторий.

```bash
BASE=http://192.168.88.68:8080
curl -fsS "$BASE/api/v1/info" | jq
curl -fsS "$BASE/api/v1/images" | jq
```

### MCP

Добавьте в MCP-клиент сервер `snx` с транспортом Streamable HTTP и URL `http://192.168.88.68:8080/mcp`.
Вызовите `runner_info` и `image_list`. Затем создайте стенд инструментом `sandbox_create` с параметрами
`{"template":"ubuntu-base","ttl":"1h"}`. Возьмите `id` и `git_url` из ответа.
Для доставки используйте `git push "$git_url" HEAD:refs/heads/main` из своего worktree. Сравните
`workspace.active_sha` из `sandbox_inspect` с `git rev-parse HEAD` при `workspace.state=ready`.
Далее доступны `sandbox_exec` с `{"id":"<id>","command":"git rev-parse HEAD"}` и `sandbox_remove` с `id`.

### curl и Git

```bash
(
    set -eu
    repo=$(mktemp -d)
    cd "$repo"
    git init --object-format=sha1
    printf 'snx-workspace-ok\n' > smoke.txt
    git add smoke.txt
    git -c user.name='SNX smoke test' -c user.email=snx@example.invalid commit -m 'Add smoke marker'
    sha=$(git rev-parse HEAD)

    created=$(curl -fsS "$BASE/api/v1/sandboxes" -H 'Content-Type: application/json' \
        --data '{"template":"ubuntu-base","ttl":"1h"}')
    id=$(printf '%s\n' "$created" | jq -er '.id')
    git_url=$(printf '%s\n' "$created" | jq -er '.git_url')
    sandbox="$BASE/api/v1/sandboxes/$id"
    printf 'Sandbox %s\nCommit %s\n' "$id" "$sha"
    git push "$git_url" HEAD:refs/heads/main

    for try in $(seq 1 60); do
        current=$(curl -fsS "$sandbox")
        if printf '%s\n' "$current" | jq -e --arg sha "$sha" \
          '.state == "running" and .workspace.state == "ready" and .workspace.active_sha == $sha' >/dev/null; then
            break
        fi
        if printf '%s\n' "$current" | jq -e '.workspace.state == "failed"' >/dev/null; then
            break
        fi
        sleep 1
    done
    printf '%s\n' "$current" | jq -e --arg sha "$sha" \
        '.workspace | select(.state == "ready" and .active_sha == $sha)'

    result=$(curl -fsS "$sandbox/exec" -H 'Content-Type: application/json' \
        --data '{"command":"git rev-parse HEAD && cat smoke.txt"}')
    printf '%s\n' "$result" | jq -s -e '.[-1] | select(.type == "exit" and .exit_code == 0)'
    printf '%s\n' "$result" | jq -s -e -r --arg sha "$sha" \
        'map(select(.type == "stdout") | .data) | join("") | select(contains($sha) and contains("snx-workspace-ok"))'
    curl -fsS "$sandbox/files?path=%2Fworkspace%2Fsmoke.txt" -o downloaded.txt
    cmp smoke.txt downloaded.txt
    curl -fsS -X DELETE "$sandbox" | jq
)
```

При следующей итерации отправьте новый коммит в прежний `git_url`, пока стенд существует, и снова
проверьте полный `active_sha`. Получить синхронный вывод по мере поступления можно через `curl -N`.
Для фонового запуска задайте `"sync":false`, сохраните ID команды и читайте
`GET /api/v1/sandboxes/{id}/executions/{exec_id}?cursor=0` с последующим `next_cursor`.

`POST /stop` и `POST /start` добавляются к URL стенда. Stop освобождает RAM и CPU, сохраняет диск и назначения портов.
`PATCH /ttl` с `{"ttl":"2h"}` отсчитывает новый срок с момента вызова, `{"ttl":0}` отключает срок.
`DELETE` удаляет данные стенда. Заброшенные стенды с TTL удаляются фоновым проходом каждые 10 секунд.
Сохраняйте нужные артефакты на MacBook до удаления.

## Изменить адрес или обновить SNX

При смене IP MacBook отредактируйте правило `owner` в `/etc/snx/bridge.nft`. Проверьте конфигурацию
через `nft -c -f /etc/snx/bridge.nft` и примените через `/usr/local/sbin/snx-bridge`. Проверьте вход с нового IP.
Прямой запуск сценария обновляет правила, пока Incus и стенды работают.

При смене IP хоста или диапазона портов выполните шаги в этом порядке.

1. Выгрузите нужные результаты и приостановите новые запросы с MacBook. Остановите все стенды SNX
   через `sandbox_stop` или `POST /api/v1/sandboxes/{id}/stop`. Проверьте, что контейнеры остановлены,
   а их прокси больше не слушают старые порты. Сохраните параметры публикаций, которые надо восстановить.
   Удалите прежние назначения через `sandbox_unpublish`, пока API работает. Они хранят исходный IP и порт.
2. Выполните `systemctl stop snx.service` и проверьте через `ss -H -lnutp`, что старый сокет API и прокси SNX закрыты.
   До этой проверки держите прежний адрес и диапазон под действующими правилами firewall.
3. Закрепите новый адрес, согласуйте `listen` и диапазон в `/etc/snx/snx.json` с `/etc/snx/bridge.nft`.
   Проверьте доступность портов и примените новые правила до запуска `snx.service`.
4. Обновите на MacBook адрес MCP и URL Git. Снова запустите нужные стенды и создайте публикации на новом IP.
   Используйте `git_url` из текущего `sandbox_inspect` либо из `sandbox_create` для нового стенда.

При смене LAN-интерфейса или подсети обновите `bridge.nft`, параметры сети Incus и `snx-bridge`.
В окно обслуживания сверьте `iptables -S FORWARD` с прежним сценарием. Удалите только два его разрешения,
подставив прежние имена интерфейсов и прежнюю подсеть. Выполните команды удаления напрямую.

```bash
iptables -w 5 -D FORWARD -i snxbr0 -o wlp6s0 -s 10.232.61.0/24 -p tcp --dport 443 -j ACCEPT
iptables -w 5 -D FORWARD -i wlp6s0 -o snxbr0 -d 10.232.61.0/24 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
```

Примените новый сценарий и проверьте DHCP Incus, маршрут и изоляцию по разделам 3 и 6.

Для обновления соберите и проверьте новый бинарник теми же командами. Дождитесь окончания команд, приёма Git
и хуков. Остановите `snx.service`, чтобы сделать согласованную резервную копию `/var/lib/snx` вместе с файлами
журнала SQLite, если они присутствуют. В резервной копии база и журнал лежат в `state`, рядом с конфигурацией,
unit и предыдущим бинарником.
Установите новый бинарник, загрузите unit при его изменении, проверьте его и запустите службу.
Если копирование завершится ошибкой, исправьте причину и повторите обновление. Служба останется остановленной.

```bash
(
    set -euo pipefail
    systemctl stop snx.service
    backup=$(mktemp -d /var/backups/snx.XXXXXX)
    chmod 700 "$backup"
    cp -a -- /var/lib/snx "$backup/state"
    cp -a -- /etc/snx/snx.json "$backup/snx.json"
    cp -a -- /usr/local/bin/snx "$backup/snx"
    cp -a -- /etc/systemd/system/snx.service "$backup/snx.service"
    printf 'Backup: %s\n' "$backup"
    pending=$(mktemp /usr/local/bin/.snx.XXXXXX)
    trap 'rm -f -- "$pending"' EXIT
    install -m 755 /tmp/snx "$pending"
    mv -T -- "$pending" /usr/local/bin/snx
    systemctl daemon-reload
    systemd-analyze verify /etc/systemd/system/snx.service
    systemctl start snx.service
    curl -fsS http://192.168.88.68:8080/api/v1/info | jq
)
```

Демон сверяет SQLite со стендами Incus перед приёмом операций. Для обновления образа соберите новую версию
под новым alias, проверьте её и направьте на неё новые запросы. Действующие стенды используют свой fingerprint.
Данные в LXC требуют отдельной копии средствами Incus, если они должны пережить восстановление хоста.

## Диагностика

- `503` при запуске. Проверьте `journalctl -u snx -b`, состояния `incus`, `snx-bridge`, `srv-snxpool.mount`,
  режим сокета и группу `incus-admin`. SNX повторяет сверку при недоступном Incus.
- `unable to confirm root quota`. Сверьте `findmnt -o TARGET,OPTIONS /srv/snxpool` и `usage.total` в ответе
  `incus query /1.0/storage-pools/snxpool/volumes/container/<id>/state`.
- Гость без адреса, DNS или HTTPS. Проверьте `incus network show snxbr0`, `nft list table inet snx`,
  `iptables -S FORWARD`, DHCP/NAT, фактический внешний интерфейс и таблицу маршрутов.
  Если firewall перезагружался отдельно, проверьте сохранность правил и заново примените `snx-bridge`.
- Docker или GPU не стартует. Посмотрите `incus info <id> --show-log` и `journalctl -u docker -u snx-cdi -b`
  внутри гостя. Проверьте путь `--network host`, версии драйвера, библиотеки образа, PCI и `nvidia-ctk cdi list`.
- `workspace.state=failed`. Прочитайте `workspace.error` и журнал хука по его ID через `/executions/{exec_id}`.
  После устранения причины вызовите `POST /retry` на URL стенда. При неизвестном результате хука сначала
  остановите и снова запустите стенд, следуя сообщению об ошибке.
- Стенд в `deleting`. Посмотрите `error` через `sandbox_inspect`. После устранения причины следующий проход
  повторит удаление. Пока оно не подтверждено, место и назначения портов учитываются.
