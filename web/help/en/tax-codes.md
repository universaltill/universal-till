---
id: tax-codes
title: Tax codes
section: Setting up your shop
order: 111
public: true
summary: "Create and edit tax codes — the dine-in rate and any takeaway rate an item is charged — and activate or deactivate them."
routes: [/catalog/tax-codes]
keywords: [tax, vat, rate, takeaway, tax code, change the vat rate, vat rate, tax rate]
---

# Tax codes

Every item in your catalog is linked to a tax code, which sets the tax rate charged on it (and, optionally, a different rate for takeaway orders). This page is where those codes are created and edited by hand — separate from Catalog, which only lets you pick an existing code for an item.

## How to use it

1. Open **Catalog → Tax codes** (manager only). The list shows every tax code, active and inactive, with its dine-in rate and any takeaway rate.
2. Click a row to load it into the form on the right, edit the name, rate or takeaway rate, and press **Save**.
3. Fill in the form without clicking a row first to create a brand new tax code. A new code is always active.
4. Use **Deactivate**/**Reactivate** to retire or restore a code instead of deleting it — items already linked to a tax code keep their link even after it's deactivated, so historical sales stay correct. There is no delete: a tax code can be referenced by items, so removing it outright isn't offered.
5. Rates are entered as a percentage — enter `19` for 19%; a dot or a comma before the decimals both work (`7.5` or `7,5`), and a rate takes at most two decimals (`7.25` is fine, `8.875` is refused). Leave the takeaway rate blank if it doesn't differ from the dine-in rate. With a tax add-on that switches rates (for example the German one), takeaway sales are charged the takeaway rate you save here, from the next sale on. That add-on cannot charge 0% for takeaway, so the till refuses `0` as a takeaway rate then. A rate typed with Arabic or Persian digits (`٧٫٥`) is read the same way. A rate of `0` really is 0% — use it for zero-rated or exempt items; only an item with no tax code at all is charged the shop's default rate.
6. A new till starts with three tax codes: **Standard VAT**, **Reduced VAT** and **Zero-rated**. When you finish setup, the till gives them your country's rates (for example 19% and 7% in Germany, 20% and 5% in the UK). **Standard VAT** only gets the standard rate you entered in setup when it is your country's usual standard rate; otherwise the code is left as it is and listed for you to check. If your country has no single reduced rate the till knows, **Reduced VAT** is switched off; create your own codes for the rates you need.
7. If this till was set up before that, or the starter codes still carry another country's rates, this page shows a warning listing each code with its current and its correct rate. Press **Use these rates** and confirm to change them. Only codes you have never edited are changed. A code your cloud catalogue manages, or one the till cannot change by itself, is only listed, with a note to check its rate: change it yourself in the form below. If you loaded the sample data, its items move to your country's codes as well (in Germany, food to 7% and drinks other than milk to 19%); when only the sample items differ, the warning says so. Loading the sample data does this for the sample items even on a till that has already sold. If the German tax add-on is installed, its takeaway rate for the sample café code moves with the code, unless you set your own. Sales from then on use the new rates; past sales keep the rate they were sold at.
8. If a row says that takeaway sales are charged another rate than the code shows, the rate was saved here without being charged, or was changed in the add-on's own settings. The till never changes it by itself. Press **Charge 7%** (with your saved rate) to charge the saved rate from now on, or **Keep 19%** (with the rate charged now) to write that rate to the code; no price changes on this till then. A deactivated code shows this too, because its items still sell at its rate.
9. When a tax add-on that switches rates is installed for the first time, takeaway sales are charged the takeaway rates already saved here. A message on this page and on the **Plugins** page lists them for 30 days. Updating the add-on, switching it off and on, or installing it again changes no rate.
10. If a plugin (e.g. the German tax add-on) needs a takeaway override that applies only to that plugin's own logic rather than every item on a tax code, use the **Manage per-plugin overrides** link, which opens that plugin's own settings page.
