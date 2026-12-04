# porteria-sync-agent

Binario pequeño (~7 MB con `-s -w`) que corre en el PC de la portería del
conjunto. Hace tres cosas:

1. **Sincroniza las listas de placas** desde la plataforma a la cámara LPR
   local: permitidas y negadas. La cámara opera offline-first — la portería
   NUNCA depende del cloud para abrir.

2. **Recibe las lecturas de la cámara** (foto + placa, en el dialecto de cada
   marca) y las reenvía a la plataforma. Sin internet, encola en disco y drena
   cuando vuelve. Nada se descarta por falta de red.

3. **Carga los pases en los terminales con QR** (Hikvision DS-K1T, desde la
   v1.6.0) y sube cada lectura de QR a la plataforma (`/credential-event`).
   Como con las placas, el terminal decide solo con su lista.

---

## Stack

- Go 1.22+
- `github.com/kardianos/service` — self-install como Windows Service / launchd / systemd
- `gopkg.in/yaml.v3` — config loader

Sin más dependencias externas para minimizar superficie de ataque y tamaño del binario.

---

## Build

```bash
make build          # plataforma actual
make windows        # Windows amd64 (deploy típico en portería)
make linux-arm64    # Raspberry Pi 3/4/5 con SO de 64 bits
make all
make test
```

El release (`.github/workflows/release.yml`) produce Windows amd64, Linux
amd64, Linux arm64 y macOS arm64, más `install.ps1` y `uninstall.ps1` en ASCII
con la versión y los hashes inyectados. Se publica solo: ver «Sacar una
versión» más abajo.

---

## Instalación (operador del conjunto)

**Qué necesita el PC:** Windows 10 u 11 (o Windows Server 2016 o más), internet y una cuenta de administrador. Nada más: el agente es un solo ejecutable, sin .NET, Java ni Python aparte; PowerShell 5.1 ya viene con Windows, y el instalador baja todo lo demás. En un Windows sin actualizar, el instalador enciende TLS 1.2 antes de descargar (el bloque del panel también).

**Un solo pegue.** El panel del conjunto arma el bloque completo al registrar
la cámara —con la llave, el token de esa cámara, la URL, la marca y la familia
del modelo ya puestos—; en el PC de la portería se abre PowerShell **como
administrador**, se pega y ya:

```powershell
Set-ExecutionPolicy -Scope Process Bypass -Force
$Token        = 'ppk_...'                          # la llave del conjunto
$DeviceToken  = 'ppd_...'                          # el token de ESTA cámara
$CloudUrl     = 'https://miconjunto.cloud.porteriaplus.com'
$CameraType   = 'hikvision'                        # hikvision | dahua | axis
$VendorFamily = 'hikvision_itc'                    # opcional, según el modelo
$guion = irm "$CloudUrl/integrations/install-script.ps1"
& ([scriptblock]::Create($guion)) -Token $Token -DeviceToken $DeviceToken -CloudUrl $CloudUrl -CameraType $CameraType -VendorFamily $VendorFamily
```

**Como bloque, no con `iex`.** `iex` ejecuta el guion en la misma ventana: su
`param()` borra `$Token`, `$DeviceToken`… y se cae con «You cannot call a
method on a null-valued expression» antes de preguntar nada. Pasándole los
datos por parámetro a un `scriptblock` no depende de eso. El panel de la
plataforma arma el bloque así desde el 2026-11-05.

Lo único que pregunta es lo que el panel no puede saber: **la IP de la cámara
y su usuario y contraseña**. Y no se pasan por la URL a propósito: quedarían
en el historial de la shell.

El guion hace, en orden:

1. Crea `C:\PorteriaAgent`, la deja **solo para Administradores y SYSTEM**
   (dueño, herencia cortada y cada archivo de adentro reiniciado) y agrega
   la exclusión de Windows Defender. Si no puede restringirla, no instala.
   Ver «Permisos de la carpeta».
2. Descarga el binario **de la misma release que el guion** (la URL lleva el
   tag; nunca `latest`) y verifica el SHA-256. Un guion que no salió de una
   release se detiene en vez de adivinar.
3. Escribe `config.yaml` (solo Admin + SYSTEM pueden leerlo) con las
   secciones `cloud`, `camera`, `poll`, `log` y `receiver` —esta última
   encendida—.
4. **Abre el puerto 8787 en el firewall de Windows** con `New-NetFirewallRule`,
   solo para la IP de la cámara. Idempotente: si la regla existe, la
   actualiza. Sin esto la cámara postea y Windows lo bota en silencio.
5. Registra y arranca el servicio `PorteriaSyncAgent`.
6. Imprime la URL exacta que hay que configurar en la cámara según su marca.

### Varios equipos en el mismo PC

Una portería puede tener la cámara de placas de la reja **y** el terminal
facial de la puerta. Cada equipo se registra aparte en el panel y cada uno
trae su bloque: se pegan los dos en el mismo PC, uno detrás del otro. El
instalador reconoce el equipo por su token (`ppd_…`):

| Equipo | Carpeta | Servicio | Puerto |
|---|---|---|---|
| El primero | `C:\PorteriaAgent` | `PorteriaSyncAgent` | 8787 |
| El segundo | `C:\PorteriaAgent\equipo-2` | `PorteriaSyncAgent-2` | 8788 |
| El n-ésimo | `C:\PorteriaAgent\equipo-N` | `PorteriaSyncAgent-N` | 8786+N |

Cada copia es independiente: si una se cae, la otra sigue. Volver a pegar el
bloque de un equipo ya instalado lo actualiza en su misma carpeta. El
desinstalador quita todas.

### Se apaga, se reinicia o se va la luz: arranca solo

En el PC de la portería o en otro de la misma red, el agente no necesita que
nadie haga nada después de instalarlo:

| Pasa | Qué hace |
|---|---|
| Se enciende o reinicia el PC (también por Windows Update) | El servicio `PorteriaSyncAgent` es de **inicio automático**: arranca con Windows, **sin que nadie inicie sesión** |
| El agente se cae | Windows lo vuelve a arrancar a los 5 s (`OnFailure`) |
| Arranca y todavía no hay red o internet | Reintenta solo, con espera creciente; mientras tanto la cámara abre con la última lista que tiene |
| Se va la luz con lecturas sin subir | La cola está **en disco**: al volver, las sube en orden |
| El PC se iba a suspender | El instalador lo evita con corriente (`powercfg … -ac 0`); la pantalla sí puede apagarse. `-SinCambiarEnergia` lo omite |

La talanquera nunca depende del agente para abrir: si el PC está apagado, la
cámara sigue abriendo con su lista. Lo que se pierde mientras tanto es que la
lista se ponga al día y que las lecturas suban, y las dos cosas se recuperan
solas al volver.

### El panel local: `http://localhost:8787`

Abierto **en el PC de la portería**, muestra en verde o en rojo si el agente
habla con la plataforma y con el equipo, cuántos pases o placas tiene
cargados y cuándo fue el último aviso del equipo, con los demás equipos del
mismo PC debajo. Desde ahí se cambian la IP, el puerto, el usuario y la
contraseña del equipo: se guarda, el agente se reinicia por dentro y, si
cambió la IP, actualiza también la regla del firewall.

Solo le contesta a ese PC (conexión desde 127.0.0.1 **y** dirección
`localhost`), guardar exige que el formulario venga de la misma página, y
nunca muestra la contraseña guardada. La llave, el token y la plataforma no
se cambian ahí: salen del panel del conjunto y se cambian reinstalando.

### Los dos tokens, y por qué van los dos

Es el error de instalación más caro y no se nota el día que pasa:

- `Token` (`ppk_…`) dice **de qué conjunto** son las lecturas.
- `DeviceToken` (`ppd_…`) dice **de cuál cámara**.

Sin el segundo, el cloud atribuye todo al primer dispositivo activo del
conjunto. En una portería con cámara de entrada **y** de salida, eso significa
que **las salidas se registran como entradas**: las visitas no se cierran y el
conteo de quién está adentro solo crece. Todo se ve funcionando.

Por eso el instalador lo pide si no viene y no deja seguir sin él. El agente
arranca con una llave `pa_…` de la plataforma anterior, pero la plataforma
actual solo acepta `ppk_…`.

### Con el archivo de GitHub, sin el bloque del panel

Para el técnico que llega sin el bloque copiado: baja `install.ps1` de la
release que fija la plataforma (hoy
[`agent-v1.7.10`](https://github.com/rguzman46/porteria-sync-agent/releases/tag/agent-v1.7.10)),
abre PowerShell **como administrador** en esa carpeta y:

```powershell
Unblock-File .\install.ps1
Set-ExecutionPolicy -Scope Process Bypass -Force
.\install.ps1 -CloudUrl https://miconjunto.cloud.porteriaplus.com -CameraType hikvision
```

Pregunta la llave, el token, la IP y la contraseña. Lo demás es igual que con
el bloque: baja el binario de esa release y verifica su SHA-256.

**Los guiones publicados son ASCII puro.** Windows PowerShell 5.1 lee un
UTF-8 sin BOM como Windows-1252, y en la v1.7.0 las tildes y rayas rompían el
guion antes de arrancar. El fuente (`scripts/`) sigue en español con tildes;
`cmd/publicar-guiones` escribe cada carácter como `$([char]0x…)` al armar la
release, y sus pruebas no dejan publicar un guion que no quede en ASCII. Por
eso el `install.ps1` de la release se lee distinto al de `scripts/`: es a
propósito.

### Desinstalar

El instalador deja el desinstalador de su misma release en
`C:\PorteriaAgent\uninstall.ps1`, verificado por hash. En PowerShell como
administrador:

```powershell
powershell -ExecutionPolicy Bypass -File C:\PorteriaAgent\uninstall.ps1
```

Quita todos los equipos del PC. `-KeepConfig` y `-KeepLogs` conservan esos
archivos.

Para quitar **uno solo**, con el nombre de su servicio (lo muestra la página
del agente, y el instalador lo dice al terminar):

```powershell
powershell -ExecutionPolicy Bypass -File C:\PorteriaAgent\uninstall.ps1 -Servicio PorteriaSyncAgent-2
```

Los demás equipos siguen funcionando. Si el que se quita es el primero
(`PorteriaSyncAgent`), se borran sus archivos y quedan las carpetas
`equipo-N` y el desinstalador; el próximo equipo que se instale ocupa su
lugar en `C:\PorteriaAgent` y en el puerto 8787.

### «La plataforma no reconoce este equipo» (401)

La plataforma contestó 401: ya no acepta la llave de esa copia del agente.
La plataforma da 401 solo por la llave (no existe, está revocada,
desactivada o vencida; una IP no permitida es 403). En la práctica, el
equipo se borró en **Cámaras de placas** (borrarlo revoca su llave) o se le
generó un token nuevo. Reintentar no lo arregla, así que el
agente no lo pinta como un corte de red: la página local lo dice con esas
palabras y muestra la línea exacta para quitar **solo esa copia**. El
instalador, al poner un equipo nuevo, avisa de las copias que estén así.

- Si el equipo ya no se usa o se reemplazó: pega esa línea.
- Si sigue en uso con un token nuevo: quita la copia y pega el bloque nuevo
  del panel. El instalador reconoce cada equipo por su token, así que un
  token nuevo sin quitar la copia vieja deja dos.

El nombre que va en esa línea sale del `estado.json` de cada copia; el
panel y el instalador solo lo usan si tiene la forma
`PorteriaSyncAgent` o `PorteriaSyncAgent-N`, porque es un comando que
alguien pega como administrador.

### A mano, si hace falta

```powershell
mkdir C:\PorteriaAgent; cd C:\PorteriaAgent
# Descarga porteria-agent.exe de la release que fija la plataforma (hoy agent-v1.7.10; no de latest)
Copy-Item config.example.yaml config.yaml
notepad config.yaml            # token, device_token, IP y credenciales de la cámara
New-NetFirewallRule -DisplayName 'Porteria Sync Agent - receptor LPR' -Direction Inbound -Protocol TCP -LocalPort 8787 -RemoteAddress <IP de la cámara> -Action Allow
.\porteria-agent.exe -install
.\porteria-agent.exe -start
.\porteria-agent.exe -status
Get-Content agent.log -Tail 50
```

En Raspberry Pi / Linux: `porteria-agent-linux-arm64 -install` registra la
unidad de systemd; el puerto se abre con `ufw allow from <IP cámara> to any port 8787`.

---

## Configuración

Ver `config.example.yaml`: cada campo está explicado ahí. Las credenciales
también pueden inyectarse por variables de entorno (sobreescriben el yaml):

```
PORTERIA_CLOUD_URL, PORTERIA_CLOUD_TOKEN, PORTERIA_DEVICE_TOKEN,
PORTERIA_CAMERA_TYPE, PORTERIA_CAMERA_FAMILY, PORTERIA_CAMERA_HOST,
PORTERIA_CAMERA_USER, PORTERIA_CAMERA_PASSWORD
```

### Quién puede postear al receptor

El puerto 8787 escucha en toda la LAN de la portería. Una lectura falsa
posteada desde otro PC abriría una visita en el panel con una foto inventada,
y las cámaras no saben mandar un Bearer. Por eso el filtro es por IP de
origen: se acepta `camera.host` y lo que esté en `receiver.allow_from` (IPs o
redes CIDR); el resto recibe **403**. `receiver.allow_any: true` lo apaga,
solo para diagnosticar. `/health` queda abierto: no escribe nada.

Para probar con curl desde el mismo PC, agrega `127.0.0.1` a `allow_from`.

### El log

`log.file` se escribe de verdad (además de la salida estándar, que captura el
gestor de servicios). Relativo → junto al `config.yaml`. Rota por tamaño:
al pasar de `max_size_mb` (10) se renombra a `.1`, `.2`… y se conservan
`keep` (3) copias. Lleva placas y nombres: lo protege la carpeta, que solo
leen Administradores y SYSTEM (el `0600` del código no cuenta en Windows).
Para leerlo, PowerShell **como administrador**.

Hasta la v1.7.7 quedaba vacío cuando el agente corría como servicio: el log
iba a la consola y al archivo con `io.MultiWriter`, que se detiene en el
primer error, y un servicio de Windows no tiene consola.

### Permisos de la carpeta

El servicio corre como **SYSTEM**. Una carpeta nueva en `C:\` hereda
«Usuarios autenticados: Modificar», así que hasta la v1.7.8 cualquier usuario
del PC —la cuenta del portero— podía cambiar `porteria-agent.exe` y quedarse
con el equipo, alterar `uninstall.ps1` antes de que lo corriera un
administrador, o leer el log y las copias `config.yaml.bak-*` (llevan la
llave). Desde la v1.7.9 el instalador deja `C:\PorteriaAgent` y todo lo de
adentro (también `equipo-N`) solo para Administradores y SYSTEM, con dueño
Administradores, cada vez que corre: **volver a pegar el bloque corrige un PC
instalado antes**. Nunca lo hace sobre la raíz de un disco, una carpeta del
sistema o una ruta incompleta (`-InstallDir C:` se leería contra la carpeta
de la ventana).

---

## Contrato con la plataforma

Todas las peticiones llevan `Authorization: Bearer <ppk_…>`,
`X-Device-Token: <ppd_…>` y `User-Agent: PorteriaSyncAgent/<versión> (<os>/<arch>)`.

### Lectura — `POST /api/v1/access/event/multipart`

| Parte | Tipo | Contenido |
|---|---|---|
| `event_data` | `application/json` | ver tabla siguiente |
| `snapshot` | `image/jpeg` (o el original) | la escena, ≤ 4 MB (se recomprime si pesa más) |
| `plate_crop` | `image/jpeg` | el recorte de la placa; **solo si la cámara lo mandó** |

`event_data`:

| Campo | Cuándo viaja | Origen |
|---|---|---|
| `plate` | siempre | la cámara, en mayúsculas sin espacios |
| `client_event_id` | siempre | el ID de la cola, o uno estable del adaptador (Dahua: hash de `PicName + AccurateTime`; Axis: `carID` + día) para que los reenvíos de la cámara no dupliquen |
| `direction` | si la cámara lo dice | `entry` \| `exit` (Hikvision forward/reverse, Axis in/out, Dahua best-effort) |
| `timestamp` | si la cámara lo dice; **nunca vacío** | ISO 8601; sin zona el cloud lo lee en hora de Bogotá |
| `confidence` | si la cámara lo dice | tal cual (0–100 o 0–1; el cloud normaliza) |
| `plate_box` | si la cámara lo entrega **en píxeles de la escena** | `{xmin, ymin, xmax, ymax}` — Hikvision `pictureInfo/plateRect`, Axis `plateCoordinates`; Dahua no (unidades sin confirmar, va en `metadata.dahua_bounding_box`) |
| `metadata` | si hay | `source`, y lo propio de cada marca (`lane`, `plate_color`, `pic_name`, `car_id`…) |

Un 2xx borra el evento de la cola. Un **4xx es permanente** (llave revocada,
payload inválido, captura apagada) y se descarta con aviso en el log. Un
**5xx, 429 o error de red es transitorio**: se reintenta con back-off 30 s →
1 min → 2 min → 5 min (tope) **sin límite de intentos**. El único techo es
la cola (10.000 eventos / 1 GB), que expulsa lo más viejo.

### Latido — `POST /api/v1/access/heartbeat`

| Campo | Para qué |
|---|---|
| `agent_version`, `system_info` | Diagnosticar sin ir al PC de la portería |
| `queue_size` | Cuántas lecturas quedaron represadas por falta de internet |
| `camera_push_ok` / `camera_push_error` | Si logró escribirle la lista a la cámara (ausente hasta el primer intento) |
| `plates_pushed` | Cuántas placas quedaron en la cámara |
| `whitelist_supported` / `blocklist_supported` | Qué listas sabe escribir el adaptador activo **de verdad** |

**Estar vivo y tener la cámara al día no son lo mismo**: el agent puede estar
corriendo, con internet, bajando la lista sin un error, y no poder escribirla
en la cámara porque le cambiaron la clave. Sin `camera_push_ok` ese estado era
invisible. Y sin `*_supported`, el panel prometía una lista negra que el
adaptador nunca escribía.

La respuesta trae `whitelist_version`. Si algún día trae `device`, el agente
lo acepta para reconfigurarse; hoy eso llega con el whitelist.

### Lista — `GET /api/v1/access/whitelist`

Con `If-Modified-Since`; 304 si nada cambió. El cuerpo trae `plates`
(permitidas) y **`blocked_plates`** (negadas, solo severidad `block`), en
claves separadas para que un agente viejo ignore las negadas en vez de
tomarlas por permitidas. El agente escribe las dos en la cámara donde el
vendor lo soporta (tabla siguiente). Opcionalmente `device.vendor_family`
para reconfigurar el adaptador en caliente.

---

## Vendors y familias soportadas

| Familia | Escritura de listas | Permitidas | Negadas | Recepción de lecturas | Estado |
|---|---|---|---|---|---|
| `hikvision_traffic` | `PUT /ISAPI/Traffic/channels/1/vehicleDetect/plateInfo` (`plateType` 0/1) | ✅ | ✅ | HTTP Listening multipart → `/lpr-event` | ✅ Estable |
| `hikvision_itc` | `PUT /ISAPI/ITC/Entrance/VCL` (`plateType` 0/1) | ✅ | ✅ | ídem | ⏳ Beta |
| `hikvision_anpr_audit` | `PUT /ISAPI/Traffic/channels/1/licensePlateAuditData?fileType=xml` (`listType` whiteList/blackList) | ✅ | ✅ | ídem | ⚠ Por confirmar |
| `dahua_itc` | **no confirmada** (ver abajo) | ❌ | ❌ | ITSAPI JSON → `/NotificationInfo/TollgateInfo` | ⏳ Solo recepción |
| `axis_vapix` | `/local/fflprapp/api.cgi` (`addplate`/`delplate`, listas `allowlist`/`blocklist`) | ✅ | ✅ | License Plate Verifier JSON → `/axis-event` | ⏳ Beta |
| `hikvision_dsk1t_qr_camara`, `hikvision_dsk1t_qr_modulo` | Pases, no placas: ISAPI `UserInfo` + `CardInfo` (un titular por pase, el código como tarjeta) | ✅ pases | — | `AccessControllerEvent` → `/acs-event` | ⏳ Beta, sin piloto |

Auth: HTTP Digest en todos.

### Terminales faciales Hikvision con QR (`hikvision_dsk1t_*`)

El visitante muestra en el terminal el QR de su pase y el terminal abre solo
(ADR-130 de la plataforma). El agente:

- **Carga los pases** que manda la nube en `credentials`: una persona por pase
  (`employeeNo` = `ppv<id>`), con su vigencia en **hora de Bogotá** y el código
  del pase como tarjeta. Sin nombre ni documento: en la pantalla sale
  «Visitante» y los últimos cuatro dígitos.
- **Solo toca lo suyo**: las personas con el prefijo `pp`. Los residentes que
  el conjunto cargó con su rostro no se modifican ni se borran nunca.
- **Recibe los eventos** en `/acs-event` y los sube a
  `/api/v1/access/credential-event/multipart`. Solo sube lo que es de un pase:
  el rostro o el llavero de un residente no sale del conjunto.

Lo que hace el instalador en el terminal (el resto lo hace el agente):
activarlo con contraseña de administrador, IP fija, encender la lectura de QR
(viene apagada) y «Subir la foto capturada al autenticar», y en *HTTP
Listening* poner `http://<IP del PC de la portería>:<puerto>/acs-event`, con el
puerto que imprime el instalador: 8787 el primer equipo del PC, 8788 el
segundo (el caso típico: la reja primero y el terminal después).

⚠️ Sin piloto: los `subEventType` de una lectura de QR, el nombre de las
partes del evento y la hora en que el equipo lee `Valid` se confirman con el
terminal al lado (`docs/investigacion-hikvision-terminales-qr.md` §9 de la
plataforma).

### Hikvision: tres endpoints, y hay que confirmar con la cámara al lado

Según la guía «How to integrate with Hikvision LPR function via ISAPI»
(v1.0.0) y lo reportado por integradores, la lista se escribe en uno de tres
sitios según la línea y el firmware:

- `vehicleDetect/plateInfo` — línea Traffic (`hikvision_traffic`).
- `ITC/Entrance/VCL` — línea ITC Entrance y firmwares viejos (`hikvision_itc`).
- `licensePlateAuditData?fileType=xml` — firmwares recientes, p. ej.
  iDS-2CD7A26 (`hikvision_anpr_audit`). Permitidas y negadas en un solo
  archivo. **El endpoint está documentado; el cuerpo XML no se ha validado
  contra un firmware físico.** Si la cámara responde 400, `GET …?fileType=xml`
  devuelve el formato exacto y lo único que hay que ajustar es
  `buildHikvisionAuditXML` en `camera_hikvision_audit.go`.

El día de la instalación se prueba el que corresponda al modelo; si la cámara
responde 404 se cambia `family` (o el modelo en el panel, que reconfigura el
agente solo) y se vuelve a probar. `docs/piloto-lpr.md` del repo principal
tiene la lista de comprobación.

**Recepción**: la cámara hace POST multipart con `anpr.xml` +
`licensePlatePicture.jpg` (recorte) + `detectionPicture.jpg` (escena). El
agente identifica cada imagen **por nombre** (parte, archivo o
`pictureInfoList` del XML), nunca por orden; con dos imágenes sin nombre, la
primera es la escena y **no se adivina** el recorte. Los rostros
(`face`, `driver`) se descartan siempre (Habeas Data). Se responde **200 con
cuerpo vacío**, que es lo que la cámara espera; un evento que no es ANPR
también se contesta 200 para que no insista.

Configuración en la cámara: `Network > Advanced > HTTP Listening` →
URL `http://<IP_PC_PORTERO>:8787/lpr-event`, POST, multipart; en
`Event > Smart Event > Plate Verification > Picture Upload` dejar escena y
recorte de placa, **nunca** rostro.

### Dahua: recibe, no escribe (todavía)

La cámara hace `POST /NotificationInfo/TollgateInfo` (lectura) y
`POST /NotificationInfo/KeepAlive` (latido) al receptor, con JSON
(`Picture.Plate.PlateNumber`, `Confidence`, `BoundingBox`, `CutoutPic.Content`
y `NormalPic.Content` en base64, `SnapInfo.AccurateTime`). El agente responde
**`{"Result": true}`**: con cualquier otra cosa la cámara reenvía el mismo
evento en bucle, y por si lo hace igual, `client_event_id` es un hash de
`PicName + AccurateTime` para que el cloud deduplique.

La **escritura de listas no está confirmada**. La versión anterior escribía en
`recordUpdater.cgi?name=AccessControlCardList`, que es la tabla de *tarjetas*
del control de acceso, no la de placas: la cámara la aceptaba y no la usaba
para abrir. Se quitó. El candidato documentado es
`name=TrafficRedList` / `TrafficBlackList`; hasta probarlo con una cámara al
lado, el adaptador reporta `whitelist_supported=false` y
`blocklist_supported=false`, el agente no intenta el push y el panel lo
muestra. Con Dahua, hoy, la cámara abre con la lista que se le cargue a mano y
la plataforma recibe las lecturas.

En la cámara: `Setting > Network > Platform Server` (o ITSAPI) → dirección
del PC, puerto 8787.

### Axis: License Plate Verifier

El ACAP hace HTTP POST con JSON: `plateASCII`/`plateUTF8`, `plateConfidence`,
`carMoveDirection` (in/out), `carID`, `carState` (`new`/`update`/`lost`),
`plateCoordinates` `[left, top, width, height]` en píxeles, `imageType`
(`plate`/`frame`/`vehicle`) e `imageArray` en base64. El agente toma **solo
`new`** por carro (o el último `lost` si en el lote no vino el `new`),
ignora los `update`, y junta las imágenes del mismo `carID` del lote. Las
`imagesURI` no se siguen: exigirían pedirle la foto a la cámara con
credenciales desde el receptor.

Listas: `addplate`/`delplate` por placa sobre `allowlist` y `blocklist`. El
agente retira lo que estaba en el push anterior y ya no está. Desde v1.5.0 ese
push anterior se guarda en `estado/axis_<host>_<puerto>.json`, junto al
binario (escritura atómica, permisos 0600): un reinicio del agente ya no
olvida qué placas retirar, y un residente dado de baja deja de abrir aunque
el agente se haya reiniciado entre medio. La conciliación
contra lo que la cámara tiene de verdad necesita `export<lista>`, cuyo formato
hay que confirmar con la cámara. La vigencia no se manda (formato sin
confirmar): el cloud ya excluye lo vencido y la placa sale en el siguiente
push. El endpoint `/local/lpv/.api` de la versión anterior no aparece en la
documentación de Axis y se reemplazó.

En la cámara: en la app License Plate Verifier, `Event > HTTP POST` →
`http://<IP_PC_PORTERO>:8787/axis-event`.

### Auto-config plug-and-play

Si `auto_config: true` (default), el agent se reconfigura en caliente cuando
el cloud reporta una `vendor_family` distinta con el whitelist. Útil cuando
el admin cambia el modelo de la cámara en el panel: el agent carga el adapter
nuevo sin reiniciar el servicio.

### Cómo agregar un nuevo vendor / familia

1. **Catálogo en el cloud** (`backend/app/tenant/lpr/catalogo.py`): una línea.
2. **Adapter Go en este repo:** `camera_<vendor>.go` que implemente
   `CameraAdapter` (`Name`, `Ping`, `Capacidades`, `SyncWhitelist`). Si el
   endpoint no está confirmado contra hardware, `Capacidades()` lo dice.
3. **Registrarlo** en `camera.go::NewCameraAdapter()` y en `familiasValidas`
   de `config.go`.
4. **Tests** en `camera_test.go` / `camera_listas_test.go`.
5. **Receiver** en `receiver.go` si el vendor empuja en un formato propio.

---

## Flujo runtime

```
┌────────────────────┐  cada 60 s   ┌─────────────────┐
│ porteria-sync-agent├─────────────►│ porteriaplus.com│
│  (PC del portero)  │              │  (API)          │
└────────────────────┘              └─────────────────┘
        │   1) POST /api/v1/access/heartbeat
        │   2) GET  /api/v1/access/whitelist (If-Modified-Since)
        │      ◄── 304 ó 200 + plates + blocked_plates
        ▼
┌────────────────────┐
│ Cámara LPR local   │  PUT lista (permitidas + negadas)
└────────────────────┘
        │  La cámara decide sola: placa → lista local → talanquera.
        └── (el cloud no está en el camino de abrir)

┌──────────────┐  POST (multipart/JSON)  ┌─────────────────────┐  multipart   ┌──────────────────────────┐
│ Cámara LPR   │ ──────────────────────► │ agent :8787         │ ───────────► │ POST /api/v1/access/     │
│              │  foto + placa           │  filtro por IP      │  event_data  │   event/multipart        │
│              │                         │  cola en disco      │  snapshot    │                          │
└──────────────┘                         │  replay con backoff │  plate_crop  └──────────────────────────┘
                                         └─────────────────────┘
```

### Resiliencia

| Falla | Comportamiento |
|---|---|
| Internet del conjunto cae | Cámara opera local. Fotos se encolan en disco — cero pérdida. |
| Cloud cae (5xx) o red intermitente | Reintento con back-off 30 s → 5 min tope, **sin límite de intentos**. |
| Cloud rechaza (4xx) | Descarte con aviso: reintentar no lo arregla. 429 cuenta como transitorio. |
| Foto de más de 4 MB | Se recomprime como JPEG (calidad descendente, luego mitad de resolución) antes de encolar. |
| Cámara se reinicia | La lista persiste en flash; en el próximo poll se reverifica. |
| Agent se detiene / PC se apaga | Lista queda en cámara; la cola en disco se drena al arrancar. |
| Cola llena (1 GB / 10k) | Expulsión FIFO de los más antiguos + warning. ~12 días de corte continuo. |
| Otro PC de la LAN postea | 403. |

---

## Logs y monitoreo

En PowerShell como administrador (la carpeta no la lee nadie más):

```powershell
Get-Content C:\PorteriaAgent\agent.log -Tail 50
Get-Content C:\PorteriaAgent\agent.log -Wait
curl http://localhost:8787/health
# → {"ok":true,"agent_version":"1.7.10","queue_items":0,"queue_bytes":0,...}
```

### Probar el receptor a mano

Con `127.0.0.1` en `receiver.allow_from`:

```bash
curl -X POST http://localhost:8787/lpr-event \
  -H "X-Agent-Source: generic" \
  -F 'event_data={"plate":"TEST01","direction":"entry","confidence":0.97}' \
  -F 'snapshot=@carro.jpg;type=image/jpeg' \
  -F 'plate_crop=@placa.jpg;type=image/jpeg'
# → 202 Accepted {"ok":true,"event_id":"...","queued":true}
```

En el log: `[receiver] encolado evento placa=TEST01` y luego
`[replay] ✓ enviado evento` cuando el cloud confirme.

Contra la plataforma real (verifica los nombres de los campos del latido):
`PP_URL=… PP_KEY=ppk_… PP_DEVICE=ppd_… go test -run TestContraPlataformaReal -v`.

---

## Sacar una versión

Todo es automático menos decidir el número:

1. En el PR, sube `AgentVersion` en `cloud.go` (p. ej. `1.7.10` → `1.7.11`) y
   agrega su fila abajo.
2. El CI (`ci.yml`) corre en el PR: `go vet`, `go test` —que incluye las
   pruebas de los guiones: ASCII, sin `exit`, comprobaciones que la release no
   anula— y lee los guiones armados con **Windows PowerShell 5.1** en un
   Windows real, como archivo y como los entrega `irm`.
3. Al mergear, `release.yml` ve que `agent-v1.7.11` no existe y la publica:
   compila, prueba, arma los guiones y crea el tag. Un merge sin cambio de
   versión no publica nada.
4. La plataforma **no** la toma sola, a propósito: una portería instala la
   versión que se probó contra la API. Se sube con una línea,
   `VERSION_AGENTE` en `backend/app/tenant/lpr/agente.py`, y la prueba
   `test_la_doc_nombra_la_version_del_agente` de la plataforma exige que la
   documentación diga la misma.

## Versionado

| Versión | Lo que añade |
|---|---|
| **v1.7.10** | La URL que el instalador pide poner en la cámara lleva la IP de este PC por la que Windows alcanza la cámara (`Find-NetRoute`). Antes era la primera IPv4 de la lista: en un PC con VirtualBox salía 192.168.56.1 y la cámara nunca habría llegado. |
| **v1.7.9** | **Seguridad.** El instalador deja `C:\PorteriaAgent` solo para Administradores y SYSTEM: hasta la v1.7.8 heredaba «Usuarios autenticados: Modificar» de `C:\`, y cualquier usuario del PC podía cambiar el `.exe` que corre como SYSTEM. Volver a pegar el bloque corrige un PC ya instalado. |
| **v1.7.8** | El `agent.log` se escribe también cuando el agente corre como servicio. Hasta la v1.7.7 quedaba vacío: el servicio de Windows no tiene consola, escribir en ella fallaba y eso cortaba la escritura al archivo. |
| **v1.7.7** | La página local nombra todas las causas del 401: además de un equipo borrado o con token nuevo, una llave desactivada o vencida. La v1.7.6 nombraba solo las dos primeras. |
| **v1.7.6** | Una copia del agente cuya llave ya no reconoce la plataforma (401: el equipo se borró en Cámaras de placas o se le generó un token nuevo) lo dice así en su página, no como «Sin conexión», y da la línea para quitar solo esa copia. El desinstalador acepta `-Servicio` para quitar un equipo sin tocar los demás, y al quitarlos todos limpia también las exclusiones de Defender de cada `equipo-N`. El instalador avisa de las copias huérfanas y, al terminar, da el comando para quitar solo ese equipo. |
| **v1.7.5** | El panel local (`http://localhost:8787`) vuelve a guardar: con `Referrer-Policy: no-referrer` Chrome y Edge mandaban el formulario con `Origin: null` y salía siempre «el formulario no viene de esta página». Ahora la política es `same-origin`, y un `Origin: null` vale solo con `Sec-Fetch-Site: same-origin`. La ficha del formulario se sigue exigiendo. |
| **v1.7.4** | El instalador evita que el PC se suspenda con corriente: un PC suspendido no sincroniza la lista ni sube lecturas. `-SinCambiarEnergia` lo omite. README: qué pasa al encender, reiniciar o cortarse la luz. |
| **v1.7.3** | El instalador enciende TLS 1.2 antes de descargar: un Windows 10 sin actualizar negociaba TLS 1.0 y GitHub lo rechazaba («No se puede crear un canal seguro SSL/TLS»). Nada más que instalar en el PC: el agente es un solo ejecutable. |
| **v1.7.2** | El instalador ya no cierra la ventana al detenerse: usaba `exit`, y el bloque del panel lo corre dentro de la ventana de quien instala, así que un error (o la v1.7.0 negándose a correr) la cerraba sin dejar leer el motivo. Ahora `return`, y una prueba impide volver a usar `exit`. |
| **v1.7.1** | El instalador funciona bajado de GitHub: los guiones se publican en ASCII (`cmd/publicar-guiones`) y Windows PowerShell 5.1 ya no los rompe ni muestra «ContraseÃ±a». La v1.7.0 se negaba a correr («no viene de una release») y se saltaba la verificación del hash: la release reemplazaba también el marcador de esas dos comprobaciones; ahora miran la forma de la URL y del hash. Deja `uninstall.ps1` en `C:\PorteriaAgent` con su hash. Textos con el dominio actual y el panel en `/lpr`. La release corre `go test`. |
| **v1.7.0** | Varios equipos en un PC (una copia por equipo: `C:\PorteriaAgent\equipo-N`, servicio `PorteriaSyncAgent-N`, puerto 8786+N; flag `-service-name`). Panel local en `http://localhost:<puerto>` con el estado y los datos del equipo; guardar valida el config completo, conserva el resto del archivo y sus permisos, recarga el agente por dentro y actualiza la regla del firewall. Windows reinicia el servicio si se cae (`OnFailure`). El instalador imprime `/acs-event` para los terminales con QR. |
| **v1.6.0** | Lectores de credenciales (ADR-130 de la plataforma): terminales faciales Hikvision con QR (`hikvision_dsk1t_qr_camara` / `_modulo`). Carga los pases por ISAPI —un titular por pase, vigencia en hora de Bogotá, el código como tarjeta, sin tocar a los residentes— y sube sus lecturas desde `/acs-event` a `/api/v1/access/credential-event/multipart`. **Beta, sin piloto con el equipo.** |
| v1.5.0 | Axis recuerda lo que empujó tras un reinicio (`estado/axis_<host>_<puerto>.json`): sin esto, una placa dada de baja seguía abriendo en una Axis si el agente se había reiniciado. |
| v1.4.0 | Contrato v1 de la API (`/api/v1/access/...`, llave `ppk_`, `client_event_id`, `confidence`, `plate_box`, `plate_crop`, sin `timestamp` vacío). Lista negra en Hikvision y Axis; `whitelist_supported`/`blocklist_supported` en el latido. Receptores nativos Dahua ITSAPI y Axis LPV; Hikvision identifica escena y recorte por nombre y recibe 200 vacío. Filtro por IP de origen (403), receiver encendido de fábrica, firewall desde el instalador, binario de la misma release. Reintentos sin descarte por red/5xx, back-off tope 5 min. Fotos > 4 MB recomprimidas. Cola 0600/0700. `log.file` con rotación. Build linux-arm64. |
| v1.3.0 | Plug-and-play multi-vendor, `digestClient` compartido y auto-configuración del adapter. |
| v0.2.0 | Receiver `:8787` + cola en disco + replay worker. |
| v0.1.0 | Whitelist sync + heartbeat. Adapter Hikvision. Self-install como Windows Service. |

**Compatibilidad**: una config sin `cloud.device_token` sigue funcionando (el
cloud cae al primer dispositivo). Una sin sección `receiver:` ahora **sí**
recibe fotos: para apagarlo hay que ponerlo explícito. Las llaves `pa_…` las
acepta el agente, pero la plataforma actual solo acepta `ppk_…`. Los campos nuevos del latido y del evento son opcionales
del lado del cloud.

---

## Licencia

MIT.
