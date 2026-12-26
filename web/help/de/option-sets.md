---
id: option-sets
title: Optionssets
section: Ihr Geschäft einrichten
order: 112
public: true
summary: "Eine wiederverwendbare Werteliste einmal anlegen — Größe: S / M / L — und daraus die Varianten eines Artikels in einem Schritt erzeugen, für beliebig viele Artikel."
routes: [/catalog/option-sets]
keywords: [optionssets, varianten, größe, farbe, erzeugen, sku, größen, farben, größen und farben]
---

# Optionssets

Ein Optionsset ist eine benannte, wiederverwendbare Werteliste — **Größe** mit S, M und L, oder **Farbe** mit Rot, Grün und Blau. Statt „S“, „M“ und „L“ bei jedem T-Shirt im Katalog von Hand einzutippen, legen Sie das Set hier einmal an und wenden es auf beliebige Artikel an; die Kasse erzeugt dann die Varianten dieses Artikels für Sie.

Jede erzeugte Variante ist eine ganz normale Variante: Sie hat eine eigene SKU, einen Preis, Bestand und Barcodes und wird genau wie eine von Hand angelegte verkauft, gedruckt und gezählt.

## Verwendung

1. Öffnen Sie den Katalog und drücken Sie **Optionssets** (neben der Schaltfläche „Anpassungsoptionen“). Geben Sie einen Namen ein — etwa *Größe* — und drücken Sie **Optionsset hinzufügen**.
2. Fügen Sie auf der Karte des Sets die Werte nacheinander mit **Wert hinzufügen** hinzu — *S*, dann *M*, dann *L*. Werte behalten die Reihenfolge, in der Sie sie eingeben; in dieser Reihenfolge werden die Varianten erzeugt.
3. Zurück auf der Katalogseite klicken Sie einen Artikel an, um seinen Editor zu öffnen, und wechseln Sie in den Reiter **Varianten**. Oberhalb des Variantenrasters haken Sie die gewünschten Optionssets an — **höchstens zwei** (zum Beispiel Größe und Farbe) — und drücken **Speichern**.
4. Drücken Sie **Varianten erzeugen**. Für jede Kombination wird eine Variante angelegt (drei bei Größe allein; Größe × Farbe mit drei Farben ergibt neun), benannt wie *S* oder *S / Rot* (die Werte werden in der Reihenfolge verbunden, in der die Sets auf dieser Seite aufgeführt sind — der Reihenfolge, in der Sie sie angelegt haben), jeweils mit einer erzeugten SKU und dem aktuellen Preis des Artikels. Danach können Sie Name, SKU oder Preis im Raster wie gewohnt bearbeiten, Barcodes anhängen und den Bestand pflegen.
5. Später einen Wert ergänzt — ein *XL*? Drücken Sie bei jedem Artikel, der das Set verwendet, erneut **Varianten erzeugen**. Es werden nur die fehlenden Kombinationen angelegt; vorhandene Varianten werden nie dupliziert, umbenannt oder entfernt, sodass ein erneuter Durchlauf immer sicher ist.

## Ein Set ändern oder löschen

- Um ein Set umzubenennen, ändern Sie den Namen oben auf seiner Karte und drücken **Umbenennen**. Zwei Sets können nicht denselben Namen haben.
- Um einen Wert zu ändern, tippen Sie auf seinen Text auf der Karte, geben den neuen ein und drücken die Eingabetaste (oder tippen woanders hin). Mit den Schaltflächen **↑** und **↓** neben einem Wert verschieben Sie ihn in der Liste nach vorn oder hinten, mit **×** entfernen Sie ihn. Bereits erzeugte Varianten behalten ihre Namen — bearbeiten Sie sie im Raster des Artikels, wenn sie passen sollen.
- Drücken Sie **Deaktivieren**, damit ein Set im Reiter **Varianten** der Artikel nicht mehr angeboten wird, ohne es zu löschen; seine Karte zeigt dann *Inaktiv*. Mit **Aktivieren** holen Sie es zurück.
- Ein Set lässt sich nur löschen, solange kein Artikel es verwendet. Bis dahin listet seine Karte diese Artikel unter **Verwendet von** auf (jeder Name öffnet den Artikel), und **Optionsset löschen** ist nicht verfügbar: Entfernen Sie zuerst den Haken beim Set im Reiter **Varianten** jedes Artikels und löschen Sie es dann.

## Gut zu wissen

- Optionssets sind für eine **Palette echter Produkte** gedacht (Größen, Farben, Packungsgrößen) — jede Kombination ist eine eigene Bestandsposition. Für eine Wahl an der Kasse, die nicht ändert, was Sie auf Lager haben („extra Shot“, „ohne Zwiebeln“), verwenden Sie stattdessen die **Anpassungsoptionen** des Artikels.
- Die hier angelegten Werte werden geteilt: Dasselbe Set *Größe* kann T-Shirts, Hoodies und Tassen steuern. Eine Änderung, welche Sets ein Artikel verwendet, wirkt sich nur darauf aus, was **Varianten erzeugen** als Nächstes anlegt — bereits erzeugte Varianten bleiben unverändert.
- Eine von Hand im Raster eingetragene Variante lässt der Generator unangetastet, auch wenn ihr Name zufällig einem Wert entspricht.
- Optionssets gelten geschäftsweit und werden von der **Hauptkasse** aus verwaltet: An einer beigetretenen Kasse zeigt das Anlegen eines Sets oder das Erzeugen von Varianten eine Meldung, die Sie zur Hauptkasse zurückverweist.
- Ein Artikel kann höchstens 100 Varianten haben, die vorhandenen mitgezählt (auch von Hand angelegte und deaktivierte). Würde das Erzeugen darüber hinausgehen, legt **Varianten erzeugen** nichts an und zeigt einen Fehler; entfernen Sie einen Wert oder verwenden Sie nur ein Set.
