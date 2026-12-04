package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Rutas de la API de acceso. Van versionadas: `/api/access/...` sin versión
// dejó de existir y respondía 404, que el agente trataba como rechazo
// permanente y descartaba la foto.
const (
	rutaWhitelist      = "/api/v1/access/whitelist"
	rutaHeartbeat      = "/api/v1/access/heartbeat"
	rutaEventMultipart = "/api/v1/access/event/multipart"
	// La lectura de un QR, una tarjeta o un tag (ADR-130 de la plataforma).
	rutaCredencialMultipart = "/api/v1/access/credential-event/multipart"
)

// Plate representa una entrada del whitelist devuelto por el cloud.
type Plate struct {
	Plate      string `json:"plate"`
	Type       string `json:"type"`  // "vehicle" | "invitation"
	Owner      string `json:"owner"` // nullable
	ValidFrom  string `json:"valid_from"`
	ValidUntil string `json:"valid_until"`
}

// DeviceMetadata es la sub-estructura `device` que el cloud puede incluir en
// la respuesta del whitelist o del latido para que el agent auto-configure
// su adapter sin que el admin edite config.yaml. La plataforma actual no la
// manda en el latido: el agente la acepta en cualquiera de las dos
// respuestas y no depende de ninguna.
type DeviceMetadata struct {
	ID           int64  `json:"id"`
	DeviceType   string `json:"device_type"`   // hikvision | dahua | axis | ...
	VendorFamily string `json:"vendor_family"` // hikvision_traffic | hikvision_itc | dahua_itc | axis_vapix | null
	DeviceModel  string `json:"device_model"`  // "DS-TCG405-E" | "ITC215-PW6M-IRLZF" | "" | null
}

// Whitelist es la respuesta completa del endpoint /api/v1/access/whitelist.
type Whitelist struct {
	Version     string  `json:"version"`
	GeneratedAt string  `json:"generated_at"`
	Plates      []Plate `json:"plates"`
	// BlockedPlates son las que la cámara NO debe dejar pasar (solo
	// severidad `block`). Van aparte para que un agente viejo las ignore en
	// vez de tomarlas por permitidas.
	BlockedPlates []Plate         `json:"blocked_plates"`
	Device        *DeviceMetadata `json:"device,omitempty"`
	// Credentials son los pases que un lector de QR tiene que dejar pasar.
	// La plataforma solo los manda a un lector cuya familia lee QR; a una
	// cámara de placas nunca. BlockedCredentials va aparte por la misma razón
	// que BlockedPlates.
	Credentials        []Credential `json:"credentials,omitempty"`
	BlockedCredentials []Credential `json:"blocked_credentials,omitempty"`
	MaxCredentials     *int         `json:"max_credentials,omitempty"`
}

// Credential es un pase para un lector que no es de placas. `Holder` es el
// titular que el equipo guarda (`v:<id>` para un pase de visitante): en
// Hikvision, ZKTeco, Dahua y Suprema la vigencia es de la persona, no de la
// tarjeta. Las fechas vienen en UTC sin zona.
type Credential struct {
	Type       string `json:"type"`       // "qr" | "tarjeta" | "tag_uhf" | "pin"
	Credential string `json:"credential"` // el número que compara el equipo
	Holder     string `json:"holder"`
	ValidFrom  string `json:"valid_from"`
	ValidUntil string `json:"valid_until"`
}

// CloudClient encapsula las llamadas HTTPS al cloud de Porteria Plus.
// Usa un único http.Client con timeouts agresivos — el polling loop debe
// fallar rápido para reintentar, no quedarse colgado bloqueando el ciclo.
type CloudClient struct {
	baseURL string
	token   string
	// deviceToken identifica a ESTA cámara. Ver `Config.Cloud.DeviceToken`:
	// sin él, el cloud atribuye todo al primer dispositivo del conjunto y en
	// una portería con entrada y salida las salidas quedan como entradas.
	deviceToken string
	http        *http.Client
	userAgent   string

	// acknowledgedLastModified es el header `Last-Modified` que el syncer
	// confirmó haber empujado exitosamente a la cámara local. Se envía como
	// `If-Modified-Since` en la siguiente request — si nada cambió el cloud
	// retorna 304 (sin body).
	//
	// pendingLastModified es lo recibido en la última respuesta 200 PERO
	// aún no empujado a la cámara. Solo se promueve a acknowledgedLastModified
	// cuando el syncer llama AckPending() tras un push exitoso.
	//
	// Sin esta separación: si la cámara local falla en el push, el cloud
	// avanza lastModified igual, próximo poll retorna 304 y la whitelist
	// queda permanentemente desincronizada hasta que algo mute en BD.
	acknowledgedLastModified string
	pendingLastModified      string
}

// AgentVersion es la versión del binario. El release la inyecta desde el tag
// (`-X main.AgentVersion=1.7.10`); este valor es el de un build local.
var AgentVersion = "1.7.10"

// ErrLlaveRechazada es el 401 de la plataforma: ya no acepta la llave de
// este equipo. La plataforma contesta 401 solo por la llave —no existe,
// está revocada, desactivada o vencida—; la IP no permitida es 403. En la
// práctica: lo borraron en Cámaras de placas (borrar la cámara revoca su
// llave, ADR-135 del API) o le generaron un token nuevo.
// No se arregla reintentando: esta copia del agente quedó huérfana, y el
// panel local lo dice con el comando exacto para quitarla.
var ErrLlaveRechazada = errors.New("la plataforma rechazó la llave de este equipo (401)")

func NewCloudClient(baseURL, token string) *CloudClient {
	return &CloudClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        4,
				MaxIdleConnsPerHost: 2,
				IdleConnTimeout:     90 * time.Second,
				// El cloud usa TLS válido — sin tweaks de cert verification.
			},
		},
		userAgent: fmt.Sprintf("PorteriaSyncAgent/%s (%s/%s)", AgentVersion, runtime.GOOS, runtime.GOARCH),
	}
}

// FetchWhitelist obtiene el whitelist actual. Retorna (whitelist, true, nil)
// si hubo cambios desde la última llamada, (nil, false, nil) si retornó 304,
// o (nil, false, err) en cualquier otro caso.
//
// Persiste internamente el header `Last-Modified` recibido para usarlo como
// `If-Modified-Since` en la próxima llamada → smart polling escalable.
func (c *CloudClient) FetchWhitelist(ctx context.Context) (*Whitelist, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+rutaWhitelist, nil)
	if err != nil {
		return nil, false, err
	}
	c.cabeceras(req)
	req.Header.Set("Accept", "application/json")
	if c.acknowledgedLastModified != "" {
		req.Header.Set("If-Modified-Since", c.acknowledgedLastModified)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		// Nada cambió — el agent NO empuja a la cámara, solo lo registra.
		return nil, false, nil

	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, 50*1024*1024)) // 50MB cap defensivo
		if err != nil {
			return nil, false, fmt.Errorf("leyendo body: %w", err)
		}
		var wl Whitelist
		if err := json.Unmarshal(body, &wl); err != nil {
			return nil, false, fmt.Errorf("parseando whitelist json: %w", err)
		}
		// Guardamos el Last-Modified como PENDIENTE — solo se promueve a
		// acknowledged cuando el syncer confirme que la cámara recibió el
		// whitelist exitosamente vía AckPending().
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			c.pendingLastModified = lm
		}
		return &wl, true, nil

	case http.StatusUnauthorized:
		return nil, false, ErrLlaveRechazada

	default:
		// Cualquier otro código: leer un poco del body para mostrar al usuario.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, fmt.Errorf("status inesperado %d: %s", resp.StatusCode, snippet)
	}
}

// HeartbeatResult resume la respuesta del cloud al heartbeat. `device` es
// opcional: la plataforma actual no lo manda y el agente no lo necesita
// (la reconfiguración sale del whitelist 200).
type HeartbeatResult struct {
	OK               bool            `json:"ok"`
	ServerTime       string          `json:"server_time"`
	WhitelistVersion string          `json:"whitelist_version"`
	Device           *DeviceMetadata `json:"device,omitempty"`
}

// Capacidades es lo que el adaptador de la cámara sabe hacer de verdad. Se
// reporta en el latido para que el panel no prometa lo que la cámara no
// cumple: una lista negra que «se sincronizó» pero nunca llegó a la cámara
// es peor que ninguna.
type Capacidades struct {
	Whitelist bool
	Blocklist bool
	// Credenciales: el adaptador escribe pases (QR, tarjetas) en el equipo.
	// Lo implementa con `LectorDeCredenciales`.
	Credenciales bool
}

// HeartbeatReport es lo que el agent cuenta de sí mismo en cada latido.
//
// Estar vivo y tener la cámara al día NO son lo mismo, y esa distinción es la
// razón de que esto exista. El agent puede estar corriendo, con internet, y
// bajando el whitelist sin un solo error, y aun así no poder escribirlo en la
// cámara —le cambiaron la clave, está apagada, el firmware no responde—. En
// ese estado el panel se veía completamente verde mientras la lista de la
// cámara llevaba semanas congelada: los residentes nuevos no entran y los
// pases revocados siguen abriendo, y nadie se entera hasta que alguien
// reclama.
//
// Los campos son opcionales (punteros / omitempty) para que un cloud viejo que
// no los conozca los ignore sin romperse.
type HeartbeatReport struct {
	// CameraPushOK es nil en el primer latido, antes de haber intentado
	// ningún push: no se ha fallado, pero tampoco se ha tenido éxito, y
	// reportar `false` haría sonar una alarma por un agent recién instalado.
	CameraPushOK    *bool
	CameraPushError string
	// QueueSize es lo que quedó represado por falta de internet. Cero es lo
	// normal; un número que crece es que no está drenando.
	QueueSize int
	// PlatesPushed son las placas que quedaron escritas en la cámara en el
	// último push exitoso.
	PlatesPushed int
	// Capacidades del adaptador activo. Nil hasta que haya adaptador.
	Capacidades *Capacidades
}

// Heartbeat reporta al cloud que el agent está vivo y **cómo le está yendo**.
// Retorna la versión actual del whitelist para que el agent sepa que hay
// cambios sin esperar al siguiente sondeo de la lista completa.
func (c *CloudClient) Heartbeat(ctx context.Context, report HeartbeatReport) (*HeartbeatResult, error) {
	payload := map[string]any{
		"agent_version": AgentVersion,
		"system_info":   fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		"queue_size":    report.QueueSize,
	}
	if report.CameraPushOK != nil {
		payload["camera_push_ok"] = *report.CameraPushOK
		if !*report.CameraPushOK && report.CameraPushError != "" {
			// Acotado: el cloud lo guarda en una columna de 500 y un error de
			// driver puede traer un volcado entero.
			payload["camera_push_error"] = truncar(report.CameraPushError, 500)
		}
		if *report.CameraPushOK && report.PlatesPushed > 0 {
			payload["plates_pushed"] = report.PlatesPushed
		}
	}
	if report.Capacidades != nil {
		payload["whitelist_supported"] = report.Capacidades.Whitelist
		payload["blocklist_supported"] = report.Capacidades.Blocklist
	}
	body, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+rutaHeartbeat, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.cabeceras(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("heartbeat: %w", ErrLlaveRechazada)
	}
	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("heartbeat status %d: %s", resp.StatusCode, snippet)
	}

	var result HeartbeatResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("parseando respuesta heartbeat: %w", err)
	}
	return &result, nil
}

// PostEventMultipartResult resume el resultado del cloud al recibir el
// evento + snapshot. Solo expone lo útil para logs del agent.
type PostEventMultipartResult struct {
	EventID      int64  `json:"event_id"`
	Plate        string `json:"plate"`
	Status       string `json:"status"` // created | duplicate | blocked
	VehicleMatch bool   `json:"vehicle_match"`
	BlocklistHit string `json:"blocklist_hit"`
}

// PostEventResultStatus categoriza el outcome para decidir si reintentamos.
type PostEventResultStatus int

const (
	// PostEventSuccess: el cloud aceptó (HTTP 2xx). Borrar de la queue.
	PostEventSuccess PostEventResultStatus = iota
	// PostEventPermanent: el cloud rechazó con 4xx (auth, payload inválido,
	// capture deshabilitada por toggle). Reintentar no va a ayudar — descartar.
	PostEventPermanent
	// PostEventTransient: error de red, 5xx, timeout. Reintentar con back-off,
	// sin límite de intentos.
	PostEventTransient
)

// PostEventMultipart envía un evento queued + su foto (y el recorte, si lo
// hay) al cloud via POST /api/v1/access/event/multipart.
//
// Retorna el status categorizado para que el replay worker decida si
// borrar de la queue (success/permanent) o reintentar (transient).
func (c *CloudClient) PostEventMultipart(ctx context.Context, ev *QueuedEvent, snapshot, recorte []byte) (PostEventResultStatus, *PostEventMultipartResult, error) {
	body, contentType, err := buildEventMultipartBody(ev, snapshot, recorte)
	if err != nil {
		return PostEventPermanent, nil, fmt.Errorf("construyendo multipart: %w", err)
	}

	ruta := rutaEventMultipart
	if ev.CredentialType != "" {
		ruta = rutaCredencialMultipart
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+ruta, body)
	if err != nil {
		return PostEventPermanent, nil, err
	}
	c.cabeceras(req)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		// Errores de red — transient, reintentar más tarde.
		return PostEventTransient, nil, err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var result PostEventMultipartResult
		if err := json.Unmarshal(respBody, &result); err != nil {
			// El cloud aceptó pero respondió shape raro — éxito desde el
			// punto de vista del agent.
			return PostEventSuccess, nil, nil
		}
		return PostEventSuccess, &result, nil
	}

	// 4xx → permanente (auth, payload, capture_snapshot=false). El 429 es la
	// excepción: es «ahora no», no «nunca».
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
		return PostEventPermanent, nil, fmt.Errorf("status %d: %s", resp.StatusCode, snippet(respBody, 256))
	}

	// 5xx / 429 / otros → transient
	return PostEventTransient, nil, fmt.Errorf("status %d: %s", resp.StatusCode, snippet(respBody, 256))
}

// buildEventMultipartBody construye el multipart que espera
// `POST /api/v1/access/event/multipart`:
//
//   - `event_data`: JSON con `plate`, `client_event_id`, y solo si existen
//     `direction`, `timestamp`, `confidence`, `plate_box`, `metadata`.
//   - `snapshot`: la escena.
//   - `plate_crop`: el recorte de la placa, solo si la cámara lo mandó.
//
// `timestamp` se omite cuando está vacío: mandarlo como `""` era un 422, y un
// 4xx es permanente para el agente, así que la foto se descartaba.
func buildEventMultipartBody(ev *QueuedEvent, snapshot, recorte []byte) (io.Reader, string, error) {
	buf := &bytes.Buffer{}
	mw := multipart.NewWriter(buf)

	datos := map[string]any{
		"plate":           ev.Plate,
		"client_event_id": ev.ClientEventID,
	}
	// Una lectura de credencial lleva su número en vez de la placa, y lo que
	// hizo el equipo. Sin placa, confianza ni recuadro: no aplican.
	if ev.CredentialType != "" {
		delete(datos, "plate")
		datos["credential_type"] = ev.CredentialType
		datos["credential"] = ev.Credential
		if ev.Opened != nil {
			datos["opened"] = *ev.Opened
		}
	}
	if datos["client_event_id"] == "" {
		datos["client_event_id"] = ev.ID
	}
	if ev.Direction != "" {
		datos["direction"] = ev.Direction
	}
	if ev.Timestamp != "" {
		datos["timestamp"] = ev.Timestamp
	}
	if conf := confianzaDelEvento(ev); conf != nil {
		datos["confidence"] = *conf
	}
	if ev.PlateBox != nil {
		datos["plate_box"] = ev.PlateBox
	}
	if len(ev.Metadata) > 0 {
		datos["metadata"] = ev.Metadata
	}
	eventJSON, err := json.Marshal(datos)
	if err != nil {
		return nil, "", err
	}

	eventHeader := textproto.MIMEHeader{}
	eventHeader.Set("Content-Disposition", `form-data; name="event_data"`)
	eventHeader.Set("Content-Type", "application/json")
	eventPart, err := mw.CreatePart(eventHeader)
	if err != nil {
		return nil, "", err
	}
	if _, err := eventPart.Write(eventJSON); err != nil {
		return nil, "", err
	}

	mimeType := ev.SnapshotMimeType
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	// Una lectura de pase puede venir sin foto; una de placa no (el receptor
	// ya la exige).
	if len(snapshot) > 0 || ev.CredentialType == "" {
		if err := escribirImagen(mw, "snapshot", "snapshot.jpg", mimeType, snapshot); err != nil {
			return nil, "", err
		}
	}
	if len(recorte) > 0 {
		if err := escribirImagen(mw, "plate_crop", "plate_crop.jpg", "image/jpeg", recorte); err != nil {
			return nil, "", err
		}
	}

	if err := mw.Close(); err != nil {
		return nil, "", err
	}

	return buf, mw.FormDataContentType(), nil
}

func escribirImagen(mw *multipart.Writer, nombre, archivo, mimeType string, datos []byte) error {
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, nombre, archivo))
	h.Set("Content-Type", mimeType)
	parte, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	_, err = parte.Write(datos)
	return err
}

// confianzaDelEvento toma la confianza del campo propio o, si el adaptador
// solo la dejó en metadata (`confidence_level` de Hikvision, `confidence`
// del genérico), la saca de ahí. El cloud normaliza 0–100 a 0–1.
func confianzaDelEvento(ev *QueuedEvent) *float64 {
	if ev.Confidence != nil {
		return ev.Confidence
	}
	for _, clave := range []string{"confidence", "confidence_level"} {
		if v, ok := ev.Metadata[clave]; ok {
			if f, ok := aFloat(v); ok {
				return &f
			}
		}
	}
	return nil
}

func aFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func snippet(b []byte, max int) string {
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "…"
}

// AckPending promueve el Last-Modified pendiente a confirmado. Debe
// llamarse SOLO después de que el syncer empujó exitosamente el whitelist
// a la cámara local. Si nunca se llama tras un fetch 200, el siguiente
// FetchWhitelist re-pedirá el mismo whitelist (el If-Modified-Since del
// próximo poll seguirá siendo el valor viejo).
//
// Si no hay pending (nunca hubo un fetch 200 desde el último ack), no hace
// nada — idempotente.
func (c *CloudClient) AckPending() {
	if c.pendingLastModified != "" {
		c.acknowledgedLastModified = c.pendingLastModified
		c.pendingLastModified = ""
	}
}

// truncar corta un texto a n bytes sin partir un carácter UTF-8 por la mitad:
// un error de la cámara puede venir en cualquier idioma y con acentos.
func truncar(texto string, n int) string {
	if len(texto) <= n {
		return texto
	}
	corte := n
	for corte > 0 && !utf8.RuneStart(texto[corte]) {
		corte--
	}
	return texto[:corte]
}

// cabeceras pone lo que va en toda petición al cloud: quién es el conjunto
// (la llave), cuál de sus cámaras (el token del dispositivo) y qué agente.
func (c *CloudClient) cabeceras(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", c.userAgent)
	if c.deviceToken != "" {
		req.Header.Set("X-Device-Token", c.deviceToken)
	}
}

// ConDeviceToken ata el cliente a una cámara concreta.
func (c *CloudClient) ConDeviceToken(token string) *CloudClient {
	c.deviceToken = token
	return c
}
