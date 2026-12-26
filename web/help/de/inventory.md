---
id: inventory
title: Bestand & Inventar
section: Ihr Geschäft einrichten
order: 120
public: true
summary: Verfolgt die vorrätigen Mengen je Artikel und Variante.
routes: [/inventory, /locations, /ui/inventory/stock-table]
# /locations is never screenshotted (docs-shots only captures routes[0]) —
# accepted gap, see e2e/tests-docs/lib.js's routedTopics() comment (ut-docs#900).
keywords: [bestand, waren, wareneingang, lagerorte, zählung, bestand zählen, inventur, lager, wie viele sind noch da]
---

# Bestand & Inventar

Verfolgt die vorrätigen Mengen je Artikel und Variante. Verkäufe verringern den Bestand automatisch; Wareneingänge und Korrekturen erfassen Lieferungen und Berichtigungen.

## Verwendung

1. Öffnen Sie „Bestand“, um die aktuellen Lagerbestände zu sehen. Jeder aktive Artikel mit Bestandsführung wird aufgeführt, auch einer, von dem Sie noch nie Ware erhalten haben: Er steht mit 0 an Ihrem Lagerort **Main**, bis Sie Bestand dafür erfassen.
2. Tippen Sie auf eine Bestandszeile, um das Wareneingangs-/Korrektur-Fenster vorausgefüllt mit diesem Artikel zu öffnen — eine eigene Hinzufügen-Schaltfläche gibt es nicht; suchen Sie den Artikel über das Suchfeld oder den Kategoriefilter und tippen Sie dann auf seine Zeile. Erfassen Sie eine Lieferung mit einem Wareneingang; verwenden Sie eine Korrektur für Schwund, Bruch oder Zählkorrekturen — geben Sie eine negative Menge ein, um Bestand zu entfernen (tippen Sie an einer Touch-Kasse zuerst auf die „-“-Taste der Bildschirmtastatur).
3. Die Bestandsseite prognostiziert, wie viele Tage der Bestand noch reicht, und schlägt vor, wie viel nachbestellt werden sollte; die Berichtsseite trägt ebenfalls einen Hinweis auf niedrigen Bestand.
4. Lagerorte (Standorte, nur Manager) sind geschäftsweit und werden immer von der **Hauptkasse** aus verwaltet: An einer beigetretenen Kasse zeigt das Anlegen, Umbenennen oder Deaktivieren eines Lagerorts stattdessen eine Meldung, die Sie zur Hauptkasse zurückverweist.
5. Tap the filter icon beside the search box to open the category list, then tap a category to narrow the list to items in that category — tapping a category that has sub-categories includes their items too. It combines with the search box; tap **All categories** to clear it.

## Wenn Sie gar keinen Bestand führen

Manche Geschäfte zählen nie Bestand — sie möchten einfach, dass sich jeder Artikel jederzeit verkaufen lässt. Aktivieren Sie dazu **Einstellungen → Bestand → „Artikel ohne Bestandsführung verkaufen“**. Artikel werden dann auch verkauft, wenn die Kasse keinen Bestandssatz für sie hat, und kein Verkauf wird jemals wegen fehlendem Bestand abgelehnt. Die Kasse sagt dann auch nicht mehr voraus, welche Artikel zur Neige gehen: kein ⚠ Hinweis „geht zur Neige“ auf der Bestands- oder Berichtsseite, keine Angaben zu verbleibenden Tagen, keine Bestellvorschläge und keine Zusammenfassung zu niedrigem Bestand im Posteingang „Mein Shop“ oder per E-Mail — Ihre Bestandsmengen bleiben sichtbar.

Lassen Sie die Option aus, wenn die Kasse den Verkauf stoppen soll, sobald ein Artikel aufgebraucht ist. Das ist die Voreinstellung — und der Grund, warum ein aus einem System ohne Bestandsführung importierter Katalog zunächst gar nichts verkaufen kann, bis Sie diese Option einschalten.

Wenn Sie aus einem System importieren, das für einen Artikel **„Bestandsführung? Nein“** vermerkt, behandelt die Kasse dessen Mengenspalte nicht als echten Lagerbestand — der Import weist Sie darauf hin, dass die Menge nicht übernommen wurde, statt einen Bestand zu erfinden, den Ihr altes System nie behauptet hat.

## Bestandsführung für einen einzelnen Artikel abschalten

Die Einstellung oben gilt geschäftsweit. Wenn nur einzelne Artikel nie Bestand führen sollen — eine reine Lieferposition, ein Fass, das Sie nicht einzeln zählen — aktivieren Sie stattdessen **„Kein Lagerbestand erfasst“** direkt am Artikel im Katalog, statt die geschäftsweite Einstellung für alles einzuschalten. Dieser Artikel verkauft sich dann uneingeschränkt, wird von jeder Bestandsprüfung übersprungen und taucht nie im Bestand oder auf einer Liste mit niedrigem Bestand auf, während alle anderen Artikel Ihres Geschäfts weiterhin normal geführt werden.
