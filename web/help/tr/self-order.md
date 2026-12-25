---
id: self-order
title: Self servis sipariş
section: Günlük satış
order: 40
public: true
summary: Müşterilerin kataloğa göz atıp kendi siparişlerini oluşturduğu müşteriye dönük mod.
---

# Self servis sipariş

Self servis sipariş, bir kasayı müşterilerin kataloğa göz atıp kendi siparişlerini oluşturduğu müşteriye dönük bir ekrana dönüştürür. Bu ekran operatöre değil müşteriye yöneliktir, bu yüzden bu el kitabına giden bir "?" bağlantısı taşımaz — bu konuyu el kitabının arama veya konu listesinden bulun. Tam kurulum kılavuzu yakında bu el kitabına eklenecek.

Bir kasayı kiosk yapmak için bir yönetici Ayarlar → Ekran → Cihaz profili altında Self-servis kiosk'u seçer ya da Kullanıcılar sayfasında Self-servis kiosk kullanıcısına bir PIN verir ve bu PIN ile giriş yapar. Her iki durumda da kasa self-servis moduna geçer ve yeniden başlatmadan sonra da bu modda kalır. Kiosk ekranındaki kilide dokunup bir yöneticinin PIN'i ile giriş yapmak kasayı normal kasa moduna geri döndürür ve satış ekranını açar. Başka bir PIN (örneğin bir kasiyerin PIN'i) reddedilir: kasa kiosk olarak kalır ve kimse oturum açmış olmaz. Bağlı bir ek kasada (bkz. [Birden fazla kasa](/help/multitill)) kiosk kullanıcısının PIN'i bunu yapmaz: giriş, önce soran ve kasayı uydu yapan Ayarlar → Cihaz profili'ni gösteren bir mesajla reddedilir. Bir uydu kasada kasa kiosk olarak kalır: bir yöneticinin PIN'i bunun yerine Ayarlar'ı açar ve kiosku olduğu gibi bırakır (müşterilere geri vermek için kilide dokunun); başka herhangi bir kullanıcının PIN'i ise kasanın bir uydu olduğunu söyleyen bir mesajla reddedilir.

Müşteriler ürünleri kategori etiketlerine dokunarak bulur — bu ekranda bilinçli olarak arama kutusu yoktur.

Kasada birden fazla dil yüklüyse, başlangıç ekranı bunları kendi adlarıyla listeler (English, Deutsch, Türkçe, العربية…). Müşteri birine dokunduğunda siparişi o dilde başlar: kioskun düğmeleri, başlıkları ve toplamları o dile geçer; Arapça ve Farsça sağdan sola okunur. Ürün adları yine sizin yazdığınız şekilde görünür. Siparişin kendisi işletmenin dilinde kaydedilir; bu yüzden mutfak fişi, satış kaydı ve raporlar değişmez. Müşterinin aldığı fiş, kioskta kendiliğinden yazdırılsın ya da kasiyer tezgâhta ödemeli bir siparişin ödemesini aldıktan sonra fiş ekranında Yazdır'a dokunsun, müşterinin dilinde yazdırılır; fiş yazıcınız o dilin harflerini basamıyorsa işletmenin dilinde yazdırılır. Satış kaydından yeniden yazdırma işletmenin kopyasıdır. Fiş yazıcısı kurulu değilken ya da yazdırma başarısız olduğunda tarayıcının yazdırma penceresinden basılan fiş de müşterinin dilinde çıkar. Sipariş bittiğinde veya kiosk bir süre dokunulmadığı için sıfırlandığında, başlangıç ekranı bir sonraki müşteri için yeniden işletmenin dilindedir. Bir dili sunmak için dil paketini Ayarlar → Dil bölümünden yükleyin.

Sepette, kasiyer sepetiyle aynı "burada / paket" seçeneği bulunur; böylece müşteri kendi siparişini paket olarak işaretleyebilir (veya geri alabilir). Bu seçim fiş, satış kaydı ve mutfak fişine işlenir; vergiyi yalnızca bölgenize özgü bir vergi eklentisi bunu farklı bir oran seçmek için kullanırsa değiştirir. Sepetteki toplam, kioskun tahsil ettiği tutarın ta kendisidir: Ayarlar'da bir servis ücreti belirlerseniz veya bölgenize özgü bir eklenti bir vergi/harç eklerse, sepet bunu gösterir ve ödeme bunu içerir — kasadaki bir satışla aynı şekilde. Sepetteki her satır ürünün fotoğrafını veya simgesini gösterir; bu görsel, ürünün kutucuğundakiyle aynıdır. Görseli ürün düzenleyicide değiştirirseniz açık bir sepet bir sonraki güncellemesinde yenisini gösterir.

Varsayılan olarak kiosk, siparişi mutfağa göndermeden önce ödemeyi (kart/temassız) kendisi alır. Ayarlar → Kiosk ödeme modu ayrıca **Kasada öde**'yi de sunar: kiosk ödeme almaz, müşteriye **C-12** gibi kısa bir sipariş numarası gösterir ve sipariş, bir kasiyer onu çağırıp ödemeyi alana kadar kasada bekletilen bir satış gibi — **Açık siparişler**'de — bekler. O anda normal bir satışa dönüşür ve mutfak fişi o anda yazdırılır. Bkz. [Açık siparişler](/help/open-orders).
