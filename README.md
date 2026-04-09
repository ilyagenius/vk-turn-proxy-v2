# vk-turn-proxy-v2

Серверный компонент для [TurnBridge](https://github.com/ilyagenius/turnbridge) — iOS-клиента, который маршрутизирует WireGuard-трафик через TURN-серверы ВКонтакте, маскируя его под видеозвонок VK.

Это **v2** — переписанная версия оригинального [vk-turn-proxy](https://github.com/cacggghp/vk-turn-proxy) с поддержкой мультистриминга и агрегацией сессий.

## Зачем нужна v2

Оригинальный vk-turn-proxy работает в режиме 1:1 — один DTLS-стрим, один UDP-сокет к WireGuard. Это ограничивает пропускную способность ~10 Mbps на TURN-комнату VK.

**vk-turn-proxy-v2** решает это через агрегацию сессий:

- Клиент открывает **N параллельных DTLS-стримов** через TURN-серверы VK
- Каждый стрим отправляет 17-байтный заголовок: `[16 байт UUID сессии] + [1 байт stream ID]`
- Сервер группирует стримы по UUID — все стримы одного клиента пишут в **один общий UDP-сокет** к WireGuard
- Ответы от WireGuard распределяются обратно по стримам **round-robin**

## Мультируминг (multi-room)

VK ограничивает пропускную способность ~10 Mbps на одну TURN-комнату. Чтобы обойти это ограничение, TurnBridge поддерживает мультируминг — несколько VK-звонков одновременно.

В iOS-клиенте указываются ссылки через запятую:

```
https://vk.com/call/join/LINK_1,https://vk.com/call/join/LINK_2,https://vk.com/call/join/LINK_3
```

Стримы автоматически распределяются по комнатам round-robin. Например, 6 воркеров на 3 комнаты = по 2 стрима на комнату. Все стримы приходят на один vk-turn-proxy-v2, который агрегирует их в один UDP-сокет к WireGuard.

**Результат:** 3 комнаты × ~10 Mbps ≈ 30 Mbps.

## Установка

### Docker (рекомендуется)

```bash
docker build -t vk-turn-proxy-v2 .
docker run -d --restart always --network host \
  vk-turn-proxy-v2 -listen 0.0.0.0:56000 -connect 127.0.0.1:51820
```

Где `127.0.0.1:51820` — адрес WireGuard на том же сервере.

### Из исходников

```bash
go build -o vk-turn-proxy-v2 ./server/
./vk-turn-proxy-v2 -listen 0.0.0.0:56000 -connect 127.0.0.1:51820
```

## Параметры

| Флаг | Env | По умолчанию | Описание |
|------|-----|-------------|----------|
| `-listen` | — | `0.0.0.0:56000` | Адрес DTLS-сервера |
| `-connect` | `CONNECT_ADDR` | — | Адрес WireGuard бэкенда |

## Протокол

```
Клиент (TurnBridge)                    vk-turn-proxy-v2                 WireGuard
    │                                        │                              │
    │──── DTLS handshake ───────────────────>│                              │
    │──── 17 bytes [UUID + streamID] ──────>│                              │
    │                                        │──── UDP dial ──────────────>│
    │                                        │   (один сокет на сессию)     │
    │──── WG packets (stream 0) ───────────>│──── WG packet ─────────────>│
    │──── WG packets (stream 1) ───────────>│──── WG packet ─────────────>│
    │──── WG packets (stream N) ───────────>│──── WG packet ─────────────>│
    │                                        │                              │
    │<─── WG response (round-robin) ────────│<─── WG packet ──────────────│
```

## Лицензия

[GNU General Public License v3.0](LICENSE)

## Благодарности

* [vk-turn-proxy](https://github.com/cacggghp/vk-turn-proxy) — оригинальный проект (GNU GPL)
* [TurnBridge](https://github.com/ilyagenius/turnbridge) — iOS-клиент
