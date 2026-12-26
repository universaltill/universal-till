---
id: customer-order-tracking
title: Müşteri sipariş takibi (QR)
section: Günlük satış
order: 46
public: true
summary: "Müşteri, self servis kioskun onay ekranındaki ya da kasada girilen bir satışın fişindeki QR kodu okutarak siparişinin durumunu kendi telefonundan izler. Shop, Pro ve Multi-location planlarına dahildir."
routes: []
---

# Müşteri sipariş takibi (QR)

Müşteri bir QR kodu okutarak siparişinin durumunu kendi telefonundan izler: self servis kioskta sipariş verdikten sonra (ister orada ödemiş ister kasada ödeyecek olsun) ya da personelinizin kasada girdiği bir satışın fişinden. Self servis ekranının kendisi gibi, müşterinin gördüğü sayfa da müşteriye yöneliktir; bu yüzden bu kılavuza dönen bir "?" bağlantısı taşımaz — bu konuyu kılavuzun aramasından veya konu listesinden bulun.

## Nasıl çalışır

1. Müşteri siparişini self servis kioskta tamamladığında, onay ekranı sipariş numarasının yanında bir QR kodu gösterir (onay ekranı yaklaşık 20 saniye açık kalır; okutmak için yeterli).
2. Personeliniz kasada bir satış girdiğinde, fişte **Siparişinizi takip etmek için kodu okutun** satırıyla birlikte bir QR kodu bulunur: hem yazdırılan fişte hem de ödemeden sonra ekranda gösterilen fişte. Sayfa siparişi göstermeye devam ettiği sürece fişi yeniden yazdırmak aynı QR kodunu yazdırır. Bu, aşağıdaki notlarda açıklanan fiş ayarına bağlıdır.
3. Kod okutulunca müşterinin telefonunda, mobil veriyle veya herhangi bir Wi-Fi ağıyla, bulutumuzun sipariş numarasını ve güncel durumunu gösteren küçük bir sayfası açılır — personelinizin **Siparişler** ekranında işaretlediği durumların aynısı: hazırlanıyor, hazır, teslim edildi.
4. Sayfa kendini günceller. Kasa bir değişikliği hemen bildirir; bu yüzden yeni bir sipariş veya "Hazır" dokunuşu genellikle 10 saniye içinde görünür. İnternet bağlantısı zayıfsa 2 dakika veya daha uzun sürebilir. Daha önce açılan sayfa bunu söyler ve denetlemeye devam eder.
5. Bağlantı, kioskun kullanıldığı dilde açılır. Yazdırılan bir fişin bağlantısı mağazanın dilinde açılır.
6. Müşteri kasada ödemeyi seçtiyse, personeliniz siparişin ödemesini alana kadar sayfa **Kasada ödeme bekleniyor** gösterir. Ondan sonra siparişin durumunu diğer siparişlerdeki gibi gösterir. Yaklaşık 2 saatten uzun süre ödenmeyen bir sipariş, ödenene kadar sayfada görünmez.

## Müşteri neyi görür, neyi görmez

- Sayfa **yalnızca sipariş numarasını ve durumunu** gösterir — isim, ürün, fiyat veya ödeme bilgisi yoktur. Bağlantı, tahmin edilemeyen uzun ve rastgele bir koddur; her kod yalnızca tek bir siparişe aittir.
- Bir siparişin tutarını tamamen iade ederseniz veya satışı iptal ederseniz sayfa onu iptal edilmiş olarak gösterir. Tam iadeden sonra personeliniz yine bir durum seçerse (yemek yine de gelirken yapılan bir jest iadesi), sayfa o durumu gösterir. Sipariş teslim edildikten (veya iptal edildikten) sonra bağlantı yaklaşık 2 saat daha çalışır, sonra yanıt vermez — eski bir fişin QR kodu sonsuza dek açık kalmaz.

## Notlar

- Sipariş takibi Shop, Pro ve Multi-location planlarına dahildir. Ücretsiz Yerel planda, Local Plus planında ya da ücretli özellikler duraklatılmışken (abonelik sona erdi veya kasa aboneliği 7 günden uzun süredir bulutla doğrulayamadı) onay ekranı ve fişler QR olmadan gösterilir; siparişin veya satışın kendisi bundan asla etkilenmez.
- QR kodu için kasanın bulutumuza bağlı ve çevrimiçi olması gerekir. Kasa çevrimdışıyken sayfa bildirilen son durumu göstermeye devam eder. Kasanın kendi ağ adresi hiçbir QR kodunda ya da fişte görünmez.
- Mağazanın her kasası QR kodunu gösterebilir: ana kasa, ek kasa ve self servis kiosk. Ek kasa siparişlerini ana kasaya iletir, buluta ana kasa bildirir; bu yüzden ana kasa açık olmalıdır. Bir güncellemeden sonra ek kasanın QR kodunu göstermeye başlaması birkaç saat sürebilir.
- [Fiş tasarımcısı](/help/designer) içindeki **Sipariş takip QR kodu (Shop planı ve üstü)** kutusu, kasa fişlerindeki QR kodunu açar veya kapatır. Fiş tasarımcısını ilk kez kaydedene kadar açıktır; ancak mağazanız "Burada mı, paket mi" diye sormuyorsa (perakende ve hizmet mağazaları bu soru kapalı olarak başlar) kapalıdır. Tasarımcıyı kaydetmek kutuyu gösterildiği gibi bırakır. İadelerin ve iptal edilen satışların fişlerinde asla QR kodu bulunmaz. Planı olmayan veya bulutumuza bağlı olmayan bir kasada kutu soluk görünür ve seçilemez.
- Kimsenin **Siparişler** ekranında takip etmediği bir sipariş (kasadaki gündelik bir satış için olağan durum), satıştan 12 saat sonra yanıt vermez. Personeliniz durumunu belirlediği anda bunun yerine yukarıdaki kurallar geçerli olur. Durumu iki hafta boyunca değişmeyen açık bir sipariş artık gösterilmez.
- Fiş tasarımcısı bulutumuzda mağazanızın ana kasası olarak başka bir kasanın kayıtlı olduğunu söylüyorsa, bu kasanın fişlerinde takip QR kodu olmaz: bulut sipariş listesini yalnızca ana kasa olarak kayıtlı kasadan alır; örneğin eski, değiştirilmiş bir kasa hâlâ kayıtlıyken. Hangi kasa olduğunu bilmiyorsanız destekle iletişime geçin. Bu kasanın listesi kabul edildiğinde QR kendiliğinden geri gelir. Ek kasaları ve self servis kioskları da birkaç saat içinde QR kodunu göstermeyi bırakır ve onunla birlikte yeniden gösterir.
