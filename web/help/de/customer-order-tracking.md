---
id: customer-order-tracking
title: Kundenbestellverfolgung (QR)
section: Täglicher Verkauf
order: 46
public: true
summary: "Kunden scannen einen QR-Code, auf der Bestätigung des Selbstbedienungskiosks oder auf dem Beleg eines an der Kasse bonierten Verkaufs, um den Status ihrer Bestellung auf ihrem eigenen Telefon zu verfolgen. Teil der Tarife Shop, Pro und Multi-location."
routes: []
keywords: [verfolgung, QR, kunde, bestellstatus, selbstbedienung, telefon, beleg, kasse]
---

# Kundenbestellverfolgung (QR)

Kunden scannen einen QR-Code, um den Status ihrer Bestellung auf ihrem eigenen Telefon zu verfolgen: nach der Bestellung am Selbstbedienungskiosk (egal ob sie dort bezahlt haben oder an der Theke bezahlen) oder vom Beleg eines Verkaufs, den Ihr Personal an der Kasse boniert. Wie der Selbstbedienungsbildschirm selbst richtet sich die vom Kunden gesehene Seite an den Kunden und trägt daher keinen „?“-Link zurück zu diesem Handbuch — finden Sie dieses Thema über die Suche oder die Themenliste des Handbuchs.

## Funktionsweise

1. Schließt ein Kunde eine Bestellung am Selbstbedienungskiosk ab, zeigt der Bestätigungsbildschirm einen QR-Code neben der Bestellnummer (die Bestätigung bleibt etwa 20 Sekunden stehen — lang genug zum Scannen).
2. Boniert Ihr Personal einen Verkauf an der Kasse, trägt der Beleg einen QR-Code mit der Zeile **Scannen, um Ihre Bestellung zu verfolgen**: auf dem gedruckten Beleg und auf dem Beleg, der nach dem Bezahlen auf dem Bildschirm erscheint. Ein Nachdruck des Belegs druckt denselben QR-Code, solange die Seite die Bestellung noch zeigt. Das hängt von der Beleg-Einstellung ab, die in den Hinweisen unten beschrieben ist.
3. Das Scannen öffnet auf dem Telefon des Kunden, über mobile Daten oder ein beliebiges WLAN, eine kleine Seite unserer Cloud mit der Bestellnummer und ihrem aktuellen Status — dieselben Status, die Ihr Personal auf dem Bildschirm **Bestellungen** setzt: in Zubereitung, fertig, abgeholt.
4. Die Seite aktualisiert sich selbst. Die Kasse meldet eine Änderung sofort; eine neue Bestellung oder ein Tippen auf „Fertig“ erscheint daher meist innerhalb von 10 Sekunden. Bei schlechter Internetverbindung kann es 2 Minuten oder länger dauern. Wird die Seite vorher geöffnet, sagt sie das und prüft weiter.
5. Der Link öffnet sich in der Sprache, in der der Kiosk gerade verwendet wurde. Der Link eines gedruckten Belegs öffnet sich in der Sprache des Geschäfts, der Beleg auf dem Bildschirm nach der Zahlung in der Sprache der Kassenoberfläche.
6. Hat der Kunde „An der Theke zahlen“ gewählt, zeigt die Seite **Wartet auf Zahlung an der Theke**, bis Ihr Personal die Bestellung kassiert hat. Danach zeigt sie den Status der Bestellung wie bei jeder anderen Bestellung. Eine Bestellung, die länger als etwa 2 Stunden unbezahlt bleibt, erscheint erst wieder auf der Seite, wenn sie bezahlt ist.

## Was der Kunde sehen kann und was nicht

- Die Seite zeigt **nur die Bestellnummer und ihren Status** — keine Namen, keine Artikel, keine Preise, keine Zahlungsdetails. Der Link ist ein langer, zufälliger Code, der nicht erraten werden kann, und jeder gehört zu genau einer Bestellung.
- Erstatten Sie eine Bestellung vollständig oder stornieren Sie den Verkauf, zeigt die Seite sie als storniert. Setzt Ihr Team nach einer vollständigen Erstattung noch einen Status (eine Kulanzerstattung, das Essen kommt trotzdem), zeigt die Seite diesen Status. Sobald die Bestellung abgeholt (oder storniert) wurde, funktioniert der Link noch etwa 2 Stunden lang und antwortet danach nicht mehr — der QR-Code eines alten Belegs bleibt nicht ewig aktiv.

## Hinweise

- Die Bestellverfolgung gehört zu den Tarifen Shop, Pro und Multi-location. Im kostenlosen Tarif Lokal, im Tarif Local Plus oder solange kostenpflichtige Funktionen pausiert sind (Abonnement beendet, oder die Kasse konnte es seit mehr als 7 Tagen nicht bei der Cloud bestätigen), zeigen Bestätigung und Belege keinen QR-Code; die Bestellung oder der Verkauf selbst ist davon nie betroffen.
- Der QR-Code braucht eine Kasse, die mit unserer Cloud verbunden und online ist. Ist die Kasse offline, zeigt die Seite weiter den zuletzt gemeldeten Status. Die eigene Netzwerkadresse der Kasse erscheint nie auf einem QR-Code oder Beleg.
- Jede Kasse des Geschäfts kann den QR-Code zeigen: die Hauptkasse, eine zusätzliche Kasse und ein Selbstbedienungskiosk. Eine zusätzliche Kasse gibt ihre Bestellungen an die Hauptkasse weiter, die sie meldet; die Hauptkasse muss also eingeschaltet sein. Nach einem Update kann es einige Stunden dauern, bis eine zusätzliche Kasse den QR-Code zeigt.
- Das Kästchen **Bestellverfolgungs-QR-Code (ab Tarif Shop)** im [Belegdesigner](/help/designer) schaltet den QR-Code auf Kassenbelegen ein oder aus. Bis Sie den Belegdesigner zum ersten Mal speichern, ist es eingeschaltet, außer Ihr Geschäft fragt nicht nach „Vor Ort oder zum Mitnehmen“ (Einzelhandels- und Dienstleistungsgeschäfte starten mit ausgeschalteter Frage); dann ist es ausgeschaltet. Beim Speichern des Designers bleibt das Kästchen so, wie es angezeigt wird. Belege von Rückgaben und stornierten Verkäufen tragen nie einen QR-Code. Auf einer Kasse ohne den Tarif oder ohne Verbindung zu unserer Cloud ist das Kästchen ausgegraut.
- Eine Bestellung, die niemand auf dem Bildschirm **Bestellungen** verfolgt (der Normalfall bei einem alltäglichen Verkauf an der Kasse), antwortet 12 Stunden nach dem Verkauf nicht mehr. Sobald Ihr Personal ihren Status setzt, gelten stattdessen die Regeln oben. Ändert sich eine offene Bestellung zwei Wochen lang nicht, zeigt die Seite sie nicht mehr.
- Meldet der Belegdesigner, dass in unserer Cloud eine andere Kasse als Hauptkasse Ihres Geschäfts eingetragen ist, tragen die Belege dieser Kasse keinen Tracking-QR-Code: Die Cloud nimmt die Bestellliste nur von der eingetragenen Hauptkasse an, zum Beispiel solange noch eine alte, ersetzte Kasse eingetragen ist. Wenden Sie sich an den Support, wenn Sie nicht wissen, welche Kasse das ist. Der QR-Code kommt von selbst zurück, sobald die Liste dieser Kasse angenommen wird. Auch ihre Zusatzkassen und Selbstbedienungskioske zeigen den QR-Code innerhalb weniger Stunden nicht mehr und mit ihr wieder.
