# Outbounds

`outbound` - это Xray proxy profile, который выбирается в `rule` с
`action=proxy` или в client policy с `policy=proxy`.

Термины `direct`, `blocked`, `proxy`, `outbound`, `import`, `subscription`
оставлены как config/UI names.

## Built-ins

Built-in outbound tags:

- `direct`
- `blocked`

Это зарезервированные действия. Их нельзя создавать как
`config outbound`.

`proxy_default` deprecated. LuCI не должен создавать или предлагать
`proxy_default`. Старые rules с `option outbound 'proxy_default'` могут быть
normalized в первый custom outbound для compatibility.

## Creatable Outbound Types

LuCI Outbounds page создает только real proxy profiles:

- `vless`
- `hysteria2`
- `shadowsocks`
- `trojan`

Подключения отображаются компактными карточками в адаптивной сетке.
На карточке видны название, протокол, адрес с портом и задержка URLTest;
доступны проверка, редактирование и удаление. Число карточек в ряду зависит
от ширины экрана. Поиск фильтрует подключения по имени, адресу, тегу и
протоколу; фильтр сохраняется при перерисовке формы. По умолчанию карточки
следуют порядку секций UCI (стандартный порядок). Можно выбрать сортировку
по имени, без учёта флагов/значков перед названием, или по задержке: сначала меньшая измеренная задержка, затем
подключения без результата и с ошибкой. Если успешных измерений ещё нет,
выбор этого режима не меняет порядок. Сортировка и результаты сохраняются
при перерисовке формы в пределах открытой страницы; порядок UCI не меняется.

Protocol-specific fields находятся в edit dialog. Pools и subscriptions
остаются отдельными секциями.

## Latency Test

LuCI runs curl through temporary loopback HTTP listeners in Xray and shows
the measured request time on each outbound card.
The fastest successful result is highlighted; failed nodes show the error in
the indicator tooltip. LuCI polls one background `-progress` job with short
direct CGI-IO calls and updates cards incrementally. A transient polling
timeout retries the same job without starting another test. A transport failure
is shown as an interrupted test; completed proxy measurements are preserved.
No-op UCI commits are skipped before testing so they do not reload the service. A timeout or failure affects only
that outbound and does not stop the remaining tests.

The all-outbounds CLI command processes large subscriptions in batches of 32,
with four requests in parallel inside each batch. The temporary test does not
add nftables rules and does not route router self traffic through zakop TProxy.

The same report is available as JSON from the CLI:

```sh
zakopd outbounds latency
zakopd outbounds latency my_outbound
```

A warm-up pass precedes the timed pass. The displayed value comes from
curl's `time_total` in milliseconds.
This also verifies that proxy authentication and transport settings work. The
test does not create an `auto`/`urltest` routing outbound or change rule routing.

## Priority Pools

`config outbound_pool` groups at least two concrete outbounds in strict priority
order. Pools are managed on the Outbounds page and appear anywhere zakop offers
an outbound selector: rules, proxy clients, simple mode, proxy DNS, provider and
subscription updates, and the zakop updater.

```uci
config outbound_pool 'main_pool'
	option label 'Main failover'
	list outbound 'primary'
	list outbound 'backup'
	option check_url 'https://www.gstatic.com/generate_204'
	option check_interval '60'
```

The list order is the priority order. zakopd checks `primary` first and stops at
the first successful HTTP probe through the configured Xray tunnels.
It requests the selected member via the local Xray API and returns to a
higher-priority member when it recovers. New connections use that selection.

Pool constraints:

- tags are unique across concrete outbounds and pools;
- members are unique concrete outbounds; nested pools are not supported;
- a pool needs at least two members;
- `check_interval` is 5-86400 seconds;
- `check_url` must be an HTTP or HTTPS URL;
- the management controller defaults to `127.0.0.1:19090` and never adds
  router-self nft/TProxy routing.

If every member is unavailable, zakopd keeps the last selector value and retries
with a short bounded backoff until one member works. Temporary proxy operations
(subscription/provider/self updates) do not use the running selector: they try
the pool members directly and sequentially in priority order.

## Rule Selection

Rule with `action=proxy` выбирает custom outbound или priority pool:

```uci
config rule
	option action 'proxy'
	option outbound 'my_vless'
```

`direct` и `blocked` относятся к action/built-in behavior, а не к proxy outbound
selection в Rules UI.

`Auto` и пустой `Select outbound` не используются. Новый proxy rule сразу
получает первый custom outbound в порядке UCI. Если custom outbounds отсутствуют,
LuCI не создает proxy rule, а backend validation отклоняет такой config.

Выбор применяется независимо для каждого rule:

- IP/CIDR/provider packet matches направляются nftables на TProxy inbound
  выбранного outbound;
- FakeIP domain matches восстанавливают домен через Xray FakeIP mapping и
  затем попадают в ordered Xray domain route rule с тем же outbound.

## Client Selection

Client with `policy=proxy` may select a custom outbound:

```uci
config client
	option ip '192.168.8.100'
	option policy 'proxy'
	option outbound 'my_vless'
```

If a legacy proxy client has no `outbound`, config loading selects the first
custom outbound. LuCI does not expose an empty or `Auto` selection.

## Imports

`zakopd import-uri` импортирует share links и создает обычные `config outbound`
sections.

Supported schemes:

- `vless://`
- `hysteria2://`
- `hy2://`
- `ss://`
- `trojan://`

Manual import:

```sh
cat >/tmp/zakop-import.txt <<'EOF'
vless://UUID@example.com:443?security=reality&sni=example.com&pbk=PUBLIC_KEY&sid=SHORT_ID#My%20VLESS
EOF

zakopd import-uri -file /tmp/zakop-import.txt
/etc/init.d/zakop restart
```

Imported nodes:

- carry `option imported '1'`;
- are visible as cards on the Outbounds page;
- are selectable in Rules outbound dropdown;
- are ordinary editable outbounds.

## Балансировщики Xray

Импорт принимает объект конфигурации Xray, массив конфигураций и текст
в Base64. При числовом адресе в обычной подписке zakop повторяет запрос
с `User-Agent: Happ/2.0 zakopW/1` и `Accept: application/json` по тому же маршруту.
Сопоставление идёт по имени
в пределах подписки. Если заглушка и балансировщик единственные, их имена
могут различаться. Исключение действует, когда второй ответ также содержит
числовую запись с тем же именем. Она остаётся доступной для исправления,
подключение и тест для неё заблокированы. Если второй запрос завершился ошибкой, для заглушки нет прежнего
балансировщика в ответе или его новый профиль не прошёл проверку, zakop
сохраняет предыдущий рабочий профиль с его тегом и выводит предупреждение.
Остальные узлы обновляются. При следующем успешном сопоставлении обновится
и балансировщик. Ошибка основного запроса по-прежнему отменяет обновление.

Каждый элемент `routing.balancers` получает отдельную карточку и один тег
для правил, DNS и обновлений. Раскройте количество серверов в Outbounds.
В списке указаны адреса, порты и исходные теги. Резервный выход отмечен
отдельно и учитывается один раз. В Edit доступен JSON с реквизитами
подключения. Изменения из подписки перезапишут ручные правки при обновлении.

- `selector` и `burstObservatory.subjectSelector` сопоставляются с началом
  исходных тегов. Одинаковые префиксы в разных группах изолированы.
- `leastLoad` и `leastPing` используют `burstObservatory.pingConfig`.
  Поддерживаются также `random` и `roundRobin`. Значения `tolerance` и
  `expected` передаются ядру как есть. Xray ограничивает `tolerance` диапазоном
  от 0 до 1 и заменяет отрицательный `expected` нулём.
- `fallbackTag` может ссылаться на прокси или на отдельный выход `blackhole`
  без HTTP-ответа. До успешной проверки серверов `leastLoad` использует резерв.
  При `blackhole` трафик блокируется. Карточка показывает это отдельно,
  в число серверов и в проверки такой выход не входит. Прямой резерв запрещён.
- В JSON для gRPC поддерживаются булевы `mode` и `multiMode`. Для `sockopt`
  разрешены булев `tcpFastOpen`, целочисленные `tcpKeepAliveIdle`,
  `tcpKeepAliveInterval`, `tcpUserTimeout` и штатный режим `tcpNoDelay: true`.
  Устаревший `XHTTP extra.scMaxConcurrentPosts` сохраняется для редактирования.
  В Xray 26.11.9 он не применяется. Карточка показывает предупреждение,
  остальные настройки XHTTP и XMUX продолжают действовать.
- В одном процессе Xray активные группы используют общий `pingConfig`.
  Настройки задаёт первая используемая группа с `burstObservatory` в порядке
  UCI. Если параметры различаются, карточка в Outbounds покажет имя этой группы.
  Сортировка карточек на выбор не влияет. У каждой группы сохраняются собственные
  серверы, стратегия и резерв. После выключения первой группы Xray берёт настройки
  следующей активной группы при пересборке конфигурации.
- Для неиспользуемых групп фоновых проверок нет. Кнопки Test и Test all проверяют
  каждую группу отдельно с её собственными настройками. Одно значение задержки
  показывает результат запроса через выбранный Xray выход, включая возможный резерв.
- Через прокси проверяется `destination`. Если запрос не удался и задан
  `pingConfig.connectivity`, Xray проверяет доступность интернета напрямую с роутера.
  Используйте HTTP или HTTPS с публичным IPv4 или доменным именем. Переходов
  по редиректам нет. Непригодный URL пропускается с предупреждением в Outbounds.
  Если локальный или зарезервированный IP обнаружен при подключении после DNS,
  Xray пропускает прямую проверку и пишет предупреждение в свой журнал.
  Сохранённый профиль можно исправить в Edit.
- Внешние правила, входящие порты, DNS, скрипты и системные настройки
  не заменяют политику zakop. Неизвестные параметры прокси и балансировщиков
  отмечаются в Outbounds. Исправьте несовместимые записи перед выбором.
  Полный пример с тестовыми данными есть в [happ.json](../internal/xray/testdata/happ.json).

## Subscriptions

Subscription config:

```uci
config subscription 'my_sub'
	option label 'My subscription'
	option url 'https://example.com/subscription'
	option auto_update '0'
	option update_schedule 'time'
	option update_hour '0'
	option update_via 'direct'
```

Subscriptions have no enable/disable switch; `auto_update` controls only the
automatic schedule. Legacy `enabled` values are ignored. In LuCI, the URL is
shown as text in the table and edited through Edit. The Update button saves
the current settings, including a newly added subscription, before downloading;
a separate Save & Apply is not required. Update is available in both the row
actions and the edit modal.

Manual update:

```sh
zakopd subscriptions update my_sub
/etc/init.d/zakop restart
```

Omit the name in the CLI to update every subscription:

```sh
zakopd subscriptions update
```

The LuCI subscriptions section exposes `Update all`, but intentionally sends
one named update request at a time to stay below the LuCI XHR timeout. It shows
progress, continues after individual failures, and restarts zakop once after the
full sequence.

Subscription nodes are ordinary outbound sections:

```uci
config outbound 'my_sub_ab12cd34ef'
	option imported '1'
	option subscription 'my_sub'
	option tag 'my_sub_ab12cd34ef'
	option label 'Imported node'
	option type 'vless'
```

Updating a subscription replaces only nodes with matching
`option subscription`.

Обновление сохраняет ID узла при совпадении протокола, адреса, порта и
UUID/пароля, даже если изменились название или настройки транспорта.
После сопоставления всех таких узлов оставшиеся подключения могут сохранить
прежний ID при смене адреса: для этого в той же подписке должны однозначно
совпасть `label` (с учётом регистра, без пробелов по краям), протокол, порт и
учётные данные; для Shadowsocks также должен совпасть метод шифрования.
Такое сопоставление сохраняет ссылки в пулах и правилах без ручной замены.
Если среди оставшихся старых или новых узлов несколько кандидатов, автозамены
нет. Если исчезнувший узел всё ещё используется в конфигурации, обновление
отклоняется до записи изменений.

## update_via proxy

`update_via 'proxy'` does not change nft routing and does not capture
router-self traffic. It starts a temporary loopback Xray HTTP proxy and uses
`curl` through selected outbound.

```uci
config subscription 'my_sub'
	option url 'https://example.com/subscription'
	option auto_update '1'
	option update_schedule 'interval'
	option update_interval_minutes '360'
	option update_via 'proxy'
	option update_outbound 'my_vless'
```

Provider updates use the same direct/proxy update model.

## VLESS + REALITY

```uci
config outbound 'my_vless'
	option tag 'my_vless'
	option label 'My VLESS'
	option type 'vless'
	option server 'example.com'
	option port '443'
	option uuid 'a3482e88-686a-4a58-8126-99c9df64b060'
	option flow 'xtls-rprx-vision'
	option tls '1'
	option server_name 'www.example.com'
	option reality '1'
	option reality_public_key 'PUBLIC_KEY'
	option reality_short_id '0123456789abcdef'
	option alpn 'h2,http/1.1'
	option tls_min_version '1.2'
	option tls_max_version '1.3'
	option utls_fingerprint 'chrome'
	option transport 'tcp'
	option packet_encoding 'xudp'
```

## Hysteria2

```uci
config outbound 'my_hy2'
	option tag 'my_hy2'
	option label 'My Hysteria2'
	option type 'hysteria2'
	option server 'example.com'
	option port '443'
	option password 'PASSWORD'
	option server_name 'example.com'
	option insecure '0'
	option hysteria_obfs_type 'salamander'
	option hysteria_obfs_password 'OBFS_PASSWORD'
	option hysteria_down_mbps '100'
	option hysteria_up_mbps '20'
```

## Shadowsocks

```uci
config outbound 'my_ss'
	option tag 'my_ss'
	option label 'My Shadowsocks'
	option type 'shadowsocks'
	option server 'example.com'
	option port '8388'
	option method '2022-blake3-aes-128-gcm'
	option password 'PASSWORD'
```

## Trojan TLS

```uci
config outbound 'my_trojan'
	option tag 'my_trojan'
	option label 'My Trojan'
	option type 'trojan'
	option server 'example.com'
	option port '443'
	option password 'PASSWORD'
	option tls '1'
	option server_name 'example.com'
	option insecure '0'
	option tls_min_version '1.2'
	option tls_max_version '1.3'
	option transport 'ws'
	option ws_host 'example.com'
	option ws_path '/ws'
	option websocket_early_data '2048'
	option websocket_early_data_header 'Sec-WebSocket-Protocol'
```
