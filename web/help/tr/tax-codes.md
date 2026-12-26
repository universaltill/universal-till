---
id: tax-codes
title: Vergi kodları
section: Dükkanı kurma
order: 111
public: true
summary: "Vergi kodları oluşturun ve düzenleyin — salon içi oranı ve varsa farklı bir paket servis oranı — ve bunları etkinleştirin veya devre dışı bırakın."
routes: [/catalog/tax-codes]
keywords: [vergi, kdv, oran, paket servis, vergi kodu, kdv oranı, kdv oranını değiştir, vergi oranı]
---

# Vergi kodları

Katalogunuzdaki her ürün, üzerinden alınan vergi oranını (ve isteğe bağlı olarak paket servis siparişleri için farklı bir oranı) belirleyen bir vergi koduna bağlıdır. Bu sayfa, bu kodların elle oluşturulup düzenlendiği yerdir — bir ürün için yalnızca mevcut bir kodu seçmenize izin veren Katalog'dan ayrı olarak.

## Nasıl kullanılır

1. **Katalog → Vergi kodları**'nı açın (yalnızca yönetici). Liste, etkin ve devre dışı tüm vergi kodlarını, salon içi oranı ve varsa paket servis oranıyla birlikte gösterir.
2. Formu sağda doldurmak için bir satıra tıklayın, adı, oranı veya paket servis oranını düzenleyin ve **Kaydet**'e basın.
3. Yepyeni bir vergi kodu oluşturmak için önce bir satıra tıklamadan formu doldurun. Yeni bir kod her zaman etkindir.
4. Bir kodu silmek yerine emekliye ayırmak veya geri yüklemek için **Devre dışı bırak**/**Yeniden etkinleştir**'i kullanın — zaten bir vergi koduna bağlı ürünler, kod devre dışı bırakıldıktan sonra da bağlantılarını korur, böylece geçmiş satışlar doğru kalır. Silme seçeneği yoktur: bir vergi kodu ürünler tarafından referans alınabileceğinden, tamamen kaldırılması sunulmaz.
5. Oranlar yüzde olarak girilir — %19 için `19` girin; ondalıktan önce nokta veya virgül kullanılabilir (`7.5` veya `7,5`); en fazla iki ondalık basamak kabul edilir (`7.25` kabul edilir, `8.875` edilmez). Paket servis oranı salon içi orandan farklı değilse boş bırakın. `0` oranı gerçekten %0'dır — sıfır oranlı veya muaf ürünler için kullanın; yalnızca hiç vergi kodu olmayan bir ürüne mağazanın varsayılan oranı uygulanır.
6. Bir eklentinin (örneğin Alman vergi eklentisi) bir vergi kodundaki her ürün için değil, yalnızca kendi mantığı için geçerli olan bir paket servis istisnasına ihtiyacı varsa, o eklentinin kendi ayarlar sayfasını açan **Eklentiye özel istisnaları yönet** bağlantısını kullanın.
