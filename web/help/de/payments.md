---
id: payments
title: Zahlungen
section: Täglicher Verkauf
order: 20
public: true
summary: Bargeld ist eingebaut; Karte und andere Zahlungsmethoden kommen als Plugins aus dem Store — zum Beispiel Stripe mit einem Kartenlesegerät (Terminal) oder QR-Code-Zahlung.
keywords: [bargeld, karte, zahlung, wechselgeld, aufteilung, geld zurück, geld zurückgeben, rückgabe, rückerstattung, erstattung, storno, kartengerät, kartenleser, kartengerät geht nicht, mit karte zahlen, ec-karte, umtauschen, umtausch, zu viel berechnet]
---

# Zahlungen

Bargeld ist eingebaut; Karte und andere Zahlungsmethoden kommen als Plugins aus dem Store — zum Beispiel Stripe mit einem Kartenlesegerät (Terminal) oder QR-Code-Zahlung.

## Verwendung

1. Installieren Sie ein Zahlungs-Plugin aus dem Plugin-Store und geben Sie Ihre Kontoschlüssel in dessen Einstellungen ein.
2. Verwenden Sie ein Kartenlesegerät, legen Sie dessen ID in den Plugin-Einstellungen dieser Kasse fest.
3. Tippen Sie an der Kasse auf die Bezahltaste (sie zeigt die Summe), um das Zahlungsfeld zu öffnen (der Warenkorb bleibt sichtbar, während es offen ist) — die bevorzugte Methode steht vorn, und jede Schaltfläche kann eine geschätzte Gebühr anzeigen (Anbietergebühren unter Einstellungen → Zahlungen festlegen; der Prozentsatz hat höchstens zwei Nachkommastellen: `2.75` wird akzeptiert, `2.875` abgelehnt) — wählen Sie die günstigere; eine abgelehnte Karte lässt den Warenkorb unverändert. Die bevorzugte Methode ist die erste Schaltfläche des Feldes und nimmt dessen volle Breite ein — Bezahltaste, dann diese Schaltfläche belastet den genauen geschuldeten Betrag mit zwei Tipps.
4. Diese Schnellschaltflächen unter dem Reiter **Zahlen** des Feldes belasten immer den *genauen* geschuldeten Betrag in dieser einen Methode — es gibt dort keine Möglichkeit, Wechselgeld zu erfassen oder den Gesamtbetrag aufzuteilen. Für alles andere (fälliges Wechselgeld, mehr als eine Methode) verwenden Sie **Aufteilen** — siehe unten.

## Die einfache Taste „Karte“ neben einem verbundenen Kartenterminal

Die einfache Taste **Karte** bucht einen Verkauf als bezahlt. Sie fragt kein Terminal. Ist ein Kartenterminal mit der Kasse verbunden, kann ein versehentlicher Tipp auf diese Taste dazu führen, dass die Ware das Geschäft verlässt und niemand bezahlt hat. Deshalb blendet die Kasse diese Taste aus, sobald ein Kartenterminal verbunden ist. Ein Geschäft ohne verbundenes Terminal sieht sie immer.

Um sie trotzdem anzuzeigen, öffnet ein Manager **Einstellungen → Zahlungen** und setzt das Häkchen bei **Einfache Taste „Karte“ neben einem verbundenen Kartenterminal behalten**.

Wenn das verbundene Terminal defekt ist:

1. Geben Sie den Betrag selbst an einem Terminal ein, das funktioniert, und lassen Sie den Kunden dort bezahlen.
2. Tippen Sie an der Kasse auf die Bezahltaste und dann auf **Karte von Hand**.
3. Die Kasse fragt: **Hat der Kunde … am Terminal bezahlt?** Ist die Zahlung laut Beleg des Terminals erfolgt, gibt ein Manager seine PIN ein und tippt auf **Bestätigen**. Wenn nicht, tippen Sie auf **Abbrechen**: Es wird nichts erfasst.

Das gilt nur für diesen einen Verkauf. Im Kassenjournal steht bei der Zahlung **Kartenzahlung von Hand erfasst, von einem Manager bestätigt**. Ist eine frühere Kartenzahlung für denselben Verkauf noch nicht geklärt, klären Sie zuerst diese.

## Wechselgeld bei einem Barverkauf geben

Die Schnellschaltfläche „Bargeld“ kann kein Wechselgeld erfassen, da sie immer den genauen Gesamtbetrag bucht. Um Wechselgeld zurückzugeben, wechseln Sie stattdessen zum Reiter **Aufteilen**, auch bei einem ansonsten gewöhnlichen Barverkauf mit nur einer Methode:

1. Wählen Sie **Bargeld** (oder welche Methode der Kunde auch übergeben hat) und geben Sie den tatsächlich erhaltenen Betrag ein — in normalen Währungsbeträgen, z. B. `5,00`, nicht in der kleinsten Einheit.
2. Geben Sie im Feld **Wechselgeld** ein, wie viel Wechselgeld zurückzugeben ist, und dann **Zahlung hinzufügen**. Eine Karte für die ausstehende Zahlung erscheint und zeigt, was der Verkauf tatsächlich einnimmt (Betrag minus Wechselgeld), zusammen mit einem Hinweis auf das gegebene Wechselgeld direkt daneben.
3. **Verkauf abschließen**. Der Beleg erfasst sowohl den übergebenen Betrag als auch das für diese Zahlung gegebene Wechselgeld.

Was schiefgehen kann: Ein Wechselgeldbetrag, der größer ist als der übergebene Betrag, wird abgelehnt, bevor er hinzugefügt wird — korrigieren Sie den Betrag oder das Wechselgeld und versuchen Sie es erneut. Wechselgeld auf `0` (oder leer) zu lassen ist einfach eine gewöhnliche exakte Barzahlung.

## Eine Zahlung auf mehrere Methoden aufteilen

Verwenden Sie dies, wenn ein Verkauf mit mehr als einer Methode bezahlt wird — teils Karte, teils Bargeld, ein Geschenkkarten-Plugin, das den Rest auffüllt, und so weiter.

1. Öffnen Sie den Reiter **Aufteilen** unter dem Warenkorb.
2. Wählen Sie für den ersten Teilbetrag dessen Methode, geben Sie den Betrag ein (und Wechselgeld sowie optional eine Referenz — zum Beispiel eine Transaktions-ID eines Kartenlesegeräts) und dann **Zahlung hinzufügen**. Er wird einer laufenden Liste ausstehender Zahlungen hinzugefügt, jede mit ihrem Nettobetrag und einem ✕ zum Entfernen, falls Sie ihn versehentlich hinzugefügt haben.
3. Wiederholen Sie dies für jeden weiteren Teilbetrag. **Rest auffüllen** übernimmt die Rechenarbeit für Sie — es füllt das Betragsfeld mit dem, was die ausstehenden Zahlungen noch nicht abdecken, damit Sie den letzten Teilbetrag nicht selbst ausrechnen müssen.
4. Sobald die ausstehenden Zahlungen den Gesamtbetrag decken, **Verkauf abschließen**. (Benötigen Sie nur eine Zahlung, funktioniert auch das direkte Eintippen in das Formular und sofortiges Drücken von „Verkauf abschließen“ — sie wird dabei zuerst automatisch hinzugefügt.)
5. **Leeren** leert die gesamte ausstehende Liste und beginnt von vorn.

Was schiefgehen kann:

- **Verkauf abschließen** ohne eingegebenen oder ausstehenden Betrag wird mit der Aufforderung abgelehnt, zuerst eine Zahlung hinzuzufügen.
- **Verkauf abschließen**, während die ausstehenden Zahlungen den Gesamtbetrag noch nicht decken, wird mit einer Meldung abgelehnt, dass der erhaltene Betrag den Verkaufsgesamtbetrag nicht deckt — fügen Sie den Rest hinzu (oder verwenden Sie **Rest auffüllen**), bevor Sie es erneut versuchen.
- **Rest auffüllen** selbst wird abgelehnt, wenn die ausstehenden Zahlungen den Gesamtbetrag bereits decken (es gibt nichts mehr aufzufüllen) oder wenn der Warenkorb gerade nicht in einem Zustand ist, eine Zahlung anzunehmen.
- Die Felder „Betrag“ und „Wechselgeld“ hier nehmen einen normalen Währungsbetrag an (z. B. `2,50`) — anders als das kleine Rabattfeld pro Zeile im Warenkorb selbst, das die kleinste Währungseinheit erwartet (siehe den Abschnitt „Rabatte“ unter „Verkaufen & Kassieren“) — übertragen Sie diese Gewohnheit also nicht zwischen den beiden.

## Gutscheine

Um einen Gutschein zu verkaufen oder einen von der Kasse ausgegebenen Gutschein als Zahlung anzunehmen, verwenden Sie ebenfalls den Reiter **Aufteilen** — siehe [Gutscheine](/help/vouchers).
