---
id: recovery
title: Wiederherstellungsbildschirm
section: Den Betrieb führen
order: 255
public: true
summary: Was Sie sehen, wenn die Kasse nicht startet, und was jede Aktion auf diesem Bildschirm bewirkt.
keywords: [wiederherstellung, fehler, startet nicht, absturz, erneut versuchen, sicherer modus, beschädigt, protokoll, logdatei, fehlersuche, geht nicht auf, hängt, eingefroren]
---

# Wiederherstellungsbildschirm

Startet die Kasse nicht (meistens durch ein nicht sauber abgeschlossenes
Software-Update oder einen vollen Speicher), zeigt sie statt eines leeren oder
eingefrorenen Bildschirms einen Wiederherstellungsbildschirm — dieser
Bildschirm kann keinen eigenen „?“-Link zurück zu diesem Handbuch tragen, da
die Kasse selbst noch nicht normal läuft, finden Sie dieses Thema also über
die Suche oder die Themenliste des Handbuchs.

Ihre Daten werden von einem fehlgeschlagenen Start allein nie berührt — heute
liest der Wiederherstellungsbildschirm nur (Erneut versuchen und die
schreibgeschützte Sicherer-Modus-Ansicht unten); er schreibt nie etwas.

## Was der Bildschirm zeigt

- Eine einfache Erklärung dessen, was schiefgelaufen ist, und einen
  **Referenzcode** — lesen Sie ihn vor, wenn Sie den Support anrufen.
- **Erneut versuchen** — versucht einen erneuten Start. Das reicht meist aus,
  wenn das Problem vorübergehend war (z. B. mitten in einem Update).
- Trat der Fehler speziell während eines Datenbank-Updates auf, erscheint ein
  Abschnitt **Sicherer Modus** mit einem Link zum Ansehen (und Exportieren)
  der **heutigen Verkäufe**, schreibgeschützt, während das zugrunde liegende
  Problem behoben wird — sodass Sie einem Kunden weiterhin seine Summe nennen
  oder die heutigen Zahlen ausdrucken können, auch wenn die Kasse selbst nicht
  vollständig startet. Der Link zum Sicheren Modus erscheint nur auf der Kasse
  selbst; öffnen Sie diesen Bildschirm von einem anderen Computer aus, weist er
  stattdessen darauf hin.

## Wenn „Erneut versuchen“ nicht funktioniert

Kontaktieren Sie den Support mit dem auf dem Bildschirm angezeigten
Referenzcode. Je nach Ursache kann die Lösung ein weiteres Software-Update
oder das Wiederherstellen der letzten automatischen Sicherung der Kasse sein
(siehe das Thema „Datensicherungen“) — der Support teilt Ihnen mit, welches
davon.

## Wo das Protokoll der Kasse liegt

Die Kasse schreibt ein technisches Protokoll, nach dem der Support fragen kann:

- **Windows:** `%LOCALAPPDATA%\UniversalTill\logs` — fügen Sie das in die Adressleiste des Datei-Explorers ein.
- **Mac:** `~/Library/Application Support/UniversalTill/logs`
- **Linux-Desktop:** `~/.local/share/universal-till/logs`
- **Linux-Kasse, als Dienst installiert:** `/opt/unitill/data/logs`

`till.log` ist die neueste Datei, `till.log.1` bis `till.log.4` sind ältere, und `desktop.log` ist das Protokoll des App-Fensters selbst. Passwörter und Tokens werden entfernt, bevor irgendetwas geschrieben wird, und der Ordner wird nie größer als etwa 25 MB. Solange die Kasse läuft, findet ein Manager den Ordner auch unter Einstellungen → Diagnosemodus → **Protokolldateien**, mit Schaltflächen zum Kopieren des Pfads und einer Diagnose-Zusammenfassung für den Support. Die Android-App schreibt diese Dateien nicht.

## Wenn die App ein Fenster „konnte nicht gestartet werden“ öffnet

Auf einem Windows-, Mac- oder Linux-Computer kann die App statt der Kasse ein
Fenster mit dem Titel „Universal Till konnte nicht gestartet werden“
öffnen. Es erscheint, wenn das Kassenprogramm direkt nach dem Öffnen beendet
wurde und es deshalb noch nichts anzuzeigen gibt. Das ist nicht der
Wiederherstellungsbildschirm oben: Der setzt voraus, dass das Kassenprogramm
läuft. Das Fenster zeigt außerdem den Ordner mit den Protokolldateien und in
kleiner Schrift ein technisches Detail für den Support.
Das Fenster erscheint in der Sprache Ihres Computers, sofern die Kasse in
dieser Sprache verfügbar ist, sonst auf Englisch. Auf einem
Windows-Computer ohne WebView2 (siehe nächster Abschnitt) öffnet sich
dieselbe Meldung stattdessen in Ihrem Standard-Webbrowser.

1. Schließen Sie das Fenster und öffnen Sie Universal Till erneut.
2. Startet es immer noch nicht, installieren Sie Universal Till mit dem
   neuesten Installationsprogramm neu. Die Neuinstallation behält Ihre
   Verkäufe, Artikel und Einstellungen.
3. Wenn Sie Hilfe brauchen, senden Sie dem Support die Dateien `desktop.log`
   und `till.log` aus dem Ordner, den das Fenster anzeigt (siehe „Wo das
   Protokoll der Kasse liegt“ oben).

## Unter Windows: Die Kasse öffnet sich im Webbrowser statt im eigenen Fenster

Das Fenster der Kasse wird unter Windows von einer Windows-Komponente
namens WebView2 gezeichnet. Kann WebView2 nicht starten – meist direkt
nachdem Windows sie im Hintergrund aktualisiert hat, während noch eine
alte Kopie lief –, schließt sich die Kasse nicht mehr sofort wieder.
Stattdessen öffnet sie sich in Ihrem Standard-Webbrowser unter derselben
Adresse und funktioniert dort ganz normal. Starten Sie den Computer bei
Gelegenheit neu; danach erscheint wieder das eigene Fenster der Kasse.
Falls nicht, schicken Sie dem Support die Datei `desktop.log` aus dem
oben genannten Protokollordner: Sie hält fest, warum sich das Fenster
nicht öffnen ließ.

## Auf einer Android-Kasse: eine einzelne Seite lädt nicht

Das ist etwas anderes als der Wiederherstellungsbildschirm oben, bei dem
die **gesamte Kasse** nicht startet. Hier läuft die Kasse normal, aber
eine Seite konnte kurz nicht geladen werden — das Netzwerk hatte einen
Aussetzer mitten in der Navigation, oder der eigene Dienst der Kasse war
noch nicht bereit. Unten am Bildschirm erscheint ein grauer Balken mit
„Diese Seite konnte nicht geladen werden“ und einer Schaltfläche
**Zurück zur Kasse**; tippen Sie darauf, um zum Verkaufsbildschirm
zurückzukehren. Der Bildschirm über dem Balken kann kurz eine technische
Meldung auf Englisch zeigen, unabhängig von der Sprache Ihrer Kasse — das
ist normal, verwenden Sie einfach die Schaltfläche darunter. Tritt dies
wiederholt auf, kontaktieren Sie den Support und nennen Sie, welche Seite
Sie öffnen wollten.
