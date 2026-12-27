# Soliton

Basis für die Kundenseiten von Aureka Folio (Produktname, Codename Soliton): ein Inhaltsmodell, austauschbare Stile, statische Ausgabe. Dazu ein kleiner Dienst für Kontaktformular und Terminverwaltung.

## Lokal ansehen

```sh
go build -o bin/soliton ./cmd/soliton
./bin/soliton dev praxis-lindenhof                  # http://127.0.0.1:8080
./bin/soliton dev -addr :8081 atelier-nordlicht
```

`dev` baut bei Änderungen neu, sobald die Seite neu geladen wird. E-Mails werden nicht versendet, sondern unter `data/<site>/mail/` abgelegt.

## Aufbau

| Ort | Inhalt |
| --- | --- |
| `sites/<site>/site.json` | Inhalte, Domain, Stil, Öffnungszeiten. Fotos liegen in `media/` |
| `themes/base` | Gemeinsame Vorlagen, Formulare, Buchungsbaustein |
| `themes/<stil>` | `theme.json` (Farben), `style.css`, optional eigene Vorlagen |
| `internal/content/schema.go` | Blockvertrag: welche Blöcke und Felder es gibt |
| `data/<site>/` | Datenbank und Schlüssel des Kunden, nie im Repository |
| `out/<site>/current` | die veröffentlichte Seite, die letzten fünf Stände bleiben erhalten |

Seiten liefert Caddy statisch aus. Fällt der Dienst aus, bleiben sie online; nur Formular und Buchung pausieren.

## Neue Kundenseite

1. `sites/praxis-lindenhof` unter neuem Namen kopieren und `site.json` anpassen.
2. `soliton check` meldet alle Fehler auf einmal, `soliton build <site>` veröffentlicht.
3. `soliton caddy > deploy/Caddyfile`, dann Caddy und Dienst neu starten.

Ein anderer Stil ist eine Zeile: `"theme": "kontur"`. Farben lassen sich je Kunde unter `tokens` ändern; zu geringer Kontrast wird abgelehnt.

## Neuer Stil

`themes/<name>/theme.json` und `style.css` anlegen. Ohne eigene Vorlagen gelten die aus `base`; überschrieben wird nur, was anders aufgebaut sein soll (Beispiel: `themes/kontur/templates`). `go test ./internal/build` prüft, dass jeder Stil alle Inhalte aller Sites zeigt.

## Termine

`mode: "request"` reserviert die Zeit, der Inhaber bestätigt per Link in der E-Mail. `mode: "auto"` bucht sofort. Gäste sagen über ihren eigenen Link ab.

`soliton keys <site>` zeigt Kalenderadresse und Schlüssel. Anbindungen stehen in `data/<site>/integrations.json`:

| Anbindung | Zweck |
| --- | --- |
| `busyCalendars` | iCal-Adressen (Google, Outlook, Apple, Nextcloud). Deren Termine sperren Zeiten, Abgleich alle fünf Minuten |
| `caldav` | Termine direkt in einen Kalender eintragen: `url` der Sammlung, `user`, `password` |
| Kalender-Abo | `/api/calendar/<token>.ics` in jedem Kalender abonnieren |
| `webhooks` | `booking.requested`, `.confirmed`, `.declined`, `.cancelled` an n8n, Make oder eigene Dienste |
| REST | `GET /api/v1/bookings?from=&to=` und `PATCH /api/v1/bookings/<id>` mit `Authorization: Bearer <apiKey>` |
| Einbettung | Buchung auf fremden Seiten, siehe Kopf von `themes/base/assets/booking.js` und `embedOrigins` |

Webhooks sind signiert: `Soliton-Signature: t=<Zeit>,v1=<HMAC-SHA256(webhookSecret, "<Zeit>.<Body>")>`. Zustellungen werden bis zu zwölfmal wiederholt und können doppelt ankommen, `Soliton-Delivery` dient zum Erkennen.

Standardmäßig enthalten Webhooks, Kalender-Abo und CalDAV keine Namen. `personalData` je Webhook und `calendarNames` schalten sie frei. Bei Gesundheitsberufen vorher klären, ob der Zielkalender dafür geeignet ist.

Ist ein angebundener Kalender länger als zwei Stunden nicht lesbar, bestätigt Soliton nicht mehr automatisch, sondern nimmt Anfragen entgegen.

## Betrieb

```sh
cp .env.example .env            # SMTP eintragen
docker compose build
docker compose run --rm soliton build
docker compose up -d
```

Änderungen an Öffnungszeiten übernimmt der Dienst sofort. Neue Sites und `integrations.json` brauchen einen Neustart. `/healthz` meldet gescheiterte Zustellungen, `soliton retry <site>` stellt sie erneut an.

Zu sichern ist das Volume `data`.

## Grenzen

- Noch keine Bearbeitungsoberfläche für Kunden. `soliton schema` liefert dafür die Feldbeschreibung.
- Bilder werden als JPEG ausgegeben, noch nicht als WebP.
- Oberfläche und E-Mails sind deutsch und verwenden „Sie“.
- Ein Kalender je Site, keine Mitarbeiter oder Räume.
- Kein CAPTCHA. Schutz: verstecktes Feld, Begrenzung je Anschluss und je Site.
