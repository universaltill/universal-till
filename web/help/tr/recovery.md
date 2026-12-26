---
id: recovery
title: Kurtarma ekranı
section: İşi yürütme
order: 255
public: true
summary: Kasa başlatılamazsa ne görürsünüz ve o ekrandaki her eylem ne işe yarar.
keywords: [kurtarma, hata, başlamıyor, çökme, yeniden dene, güvenli mod, bozuk, günlük, günlük dosyası, sorun giderme, kasa açılmıyor, açılmıyor, dondu]
---

# Kurtarma ekranı

Kasa başlatılamazsa (çoğunlukla tam bitmemiş bir yazılım güncellemesi ya da
depolama alanının dolması nedeniyle), boş ya da donmuş bir ekran yerine bir
kurtarma ekranı gösterir — kasa henüz normal çalışmadığı için bu ekranda bu
kılavuza dönen bir "?" bağlantısı olamaz; bu konuyu kılavuzun kendi arama
veya konu listesinden bulun.

Başarısız bir başlatma verilerinize asla kendiliğinden dokunmaz — bugün
kurtarma ekranı yalnızca okur (Yeniden dene ve aşağıdaki salt okunur
güvenli mod görünümü); hiçbir şey yazmaz.

## Ekranda ne görürsünüz

- Neyin yanlış gittiğine dair sade bir açıklama ve bir **referans kodu** —
  destek aradığınızda bunu okuyun.
- **Yeniden dene** — tekrar başlatmayı dener. Sorun geçiciyse (örneğin bir
  güncelleme sırasında oluştuysa) genellikle tek gereken budur.
- Hata özellikle bir veritabanı güncellemesi sırasında oluştuysa, sorun
  çözülürken **bugünün satışlarını** salt okunur görmenizi (ve dışa
  aktarmanızı) sağlayan bir **güvenli mod** bölümü görünür — böylece kasa
  tam başlamasa bile müşteriye tutarı söyleyebilir veya bugünün rakamlarını
  yazdırabilirsiniz. Güvenli mod bağlantısı yalnızca kasanın kendisinde görünür;
  bu ekranı başka bir bilgisayardan açarsanız, onun yerine bunu belirtir.

## Yeniden dene işe yaramazsa

Ekranda gösterilen referans koduyla destek ile iletişime geçin. Nedene
bağlı olarak çözüm başka bir yazılım güncellemesi ya da kasanın son otomatik
yedeğinin geri yüklenmesi olabilir (Yedekler konusuna bakın) — hangisi
olduğunu destek size söyleyecektir.

## Kasanın günlüğü nerede

Kasa, desteğin isteyebileceği teknik bir günlük yazar:

- **Windows:** `%LOCALAPPDATA%\UniversalTill\logs` — bunu Dosya Gezgini'nin adres çubuğuna yapıştırın.
- **Mac:** `~/Library/Application Support/UniversalTill/logs`
- **Linux masaüstü:** `~/.local/share/universal-till/logs`
- **Hizmet olarak kurulmuş Linux kasa:** `/opt/unitill/data/logs`

`till.log` en yeni dosyadır, `till.log.1` ile `till.log.4` arası daha eskileridir ve `desktop.log` uygulama penceresinin kendi günlüğüdür. Herhangi bir şey yazılmadan önce parolalar ve belirteçler çıkarılır ve klasör hiçbir zaman yaklaşık 25 MB'ı aşmaz. Kasa çalışırken bir yönetici klasörü Ayarlar → Tanılama modu → **Günlük dosyaları** altında da bulabilir; orada yolu ve desteğe gönderilecek bir tanılama özetini kopyalama düğmeleri vardır. Android uygulaması bu dosyaları yazmaz.

## Uygulama "başlatılamadı" penceresi açarsa

Windows, Mac veya Linux bilgisayarda uygulama, kasa yerine "Universal Till
başlatılamadı" başlıklı bir pencere açabilir. Bu pencere, kasa programı
açıldıktan hemen sonra durduğunda ve henüz gösterilecek bir şey olmadığında
görünür. Yukarıdaki kurtarma ekranı değildir: o ekran, kasa programının
çalışıyor olmasını gerektirir. Pencere ayrıca günlük dosyalarının bulunduğu
klasörü ve küçük yazıyla destek için teknik bir ayrıntıyı gösterir.
Pencere, kasa o dilde mevcutsa bilgisayarınızın dilinde, değilse
İngilizce görünür. WebView2 olmayan bir Windows bilgisayarda (bir sonraki
bölüme bakın) aynı mesaj bunun yerine varsayılan web tarayıcınızda açılır.

1. Pencereyi kapatın ve Universal Till'i yeniden açın.
2. Yine de başlamazsa Universal Till'i en son yükleyiciyle yeniden kurun.
   Yeniden kurulum satışlarınızı, ürünlerinizi ve ayarlarınızı korur.
3. Yardıma ihtiyacınız olursa pencerenin gösterdiği klasördeki `desktop.log`
   ve `till.log` dosyalarını destek ekibine gönderin (yukarıdaki "Kasanın
   günlüğü nerede" bölümüne bakın).

## Windows'ta: kasa kendi penceresi yerine web tarayıcısında açılıyor

Kasanın Windows'taki penceresini WebView2 adlı bir Windows bileşeni
çizer. WebView2 başlayamazsa — çoğunlukla Windows onu arka planda
güncelledikten hemen sonra, eski bir kopyası hâlâ çalışırken — kasa artık
hemen kapanmaz. Bunun yerine varsayılan web tarayıcınızda aynı adreste
açılır ve orada normal şekilde çalışır. Uygun olduğunda bilgisayarı yeniden
başlatın; yeniden başlatmadan sonra kasanın kendi penceresi geri gelir.
Gelmezse, yukarıdaki günlük klasöründeki `desktop.log` dosyasını desteğe
gönderin: pencerenin neden açılamadığını kaydeder.

## Android kasada: tek bir sayfa yüklenmiyor

Bu, yukarıdaki **tüm kasanın** başlamamasıyla ilgili kurtarma ekranından
farklıdır. Burada kasa normal çalışıyor, ama bir sayfa kısa süreliğine
yüklenemedi — ağ gezinme sırasında kesildi ya da kasanın kendi servisi
henüz hazır değildi. Ekranın altında "Bu sayfa yüklenemedi" yazan gri bir
çubuk ve bir **Kasaya dön** düğmesi görünür; satış ekranına dönmek için
buna dokunun. Çubuğun üzerindeki ekran, kasanızın dili ne olursa olsun
kısa süreliğine İngilizce teknik bir mesaj gösterebilir — bu normaldir,
yalnızca altındaki düğmeyi kullanın. Bu tekrar tekrar olursa, hangi
sayfayı açmaya çalıştığınızı belirterek destek ile iletişime geçin.
