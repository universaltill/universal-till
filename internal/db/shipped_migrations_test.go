package db

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// shippedMigrationChecksums pins the MigrationChecksum of every migration
// file that has merged to main, as LITERALS — deliberately not computed
// from the files at test time, which would be a tautology.
//
// Why (ut-docs#2395, ADR-0100): on 2026-09-17 ut-docs#2312 added a
// permission by editing the already-applied baseline 001_init.sql. It
// followed the written rule of the day ("001 may still be edited freely"),
// passed review and CI, shipped in v0.19.0–v0.19.2 — and bricked every
// upgrading till at boot, because the runtime ledger guard
// (verifyAppliedMigrations, ADR-0074 Decision 3) correctly refused a file
// whose statements no longer matched what the ledger recorded. The runtime
// guard only fires on the device; THIS test fires in CI, on the PR that
// makes the edit.
//
// Every file under internal/db/migrations/ is frozen the moment it merges.
// Adding a migration is therefore two edits: the new NNN_*.sql, and its
// checksum line here (compute it with MigrationChecksum — e.g. run this
// test and copy the "got" value from the failure). Comment-only edits do
// not change MigrationChecksum and stay allowed
// (TestMigrationChecksum_IgnoresCommentsNotStatements below proves it).
//
// Version 1's value is the checksum every till that installed
// v0.1.0…v0.18.0 carries in its schema_migrations ledger — the one real
// device logs showed when v0.19.0 refused to boot. It must never move.
var shippedMigrationChecksums = map[int]string{
	1:   "ee6f0a910e4259cea503aeddb845c169e82e0d34182ef637f191c9ae1ae71b21",
	2:   "ddce349901fcf378887c14585cfef0701c81d11e14e63db7070abf5c7d07dd5c",
	3:   "7d5ef26d514a0a8572486779656df5baa1c37e45e623c2243bb75c8b5e76c842",
	4:   "7dc582689c2700049073371e8110acd168782116e621f284eeb5214394b38796",
	5:   "5f6e803e5c0dc5fa5d9261bafa1df6d9adc2b52d48b495ae37882a45eac4b404",
	6:   "055dd0d6710c859d92a3288f00a6edd117c51bb7271d9da5c7f9b834c2f99389",
	7:   "468481c7add4395d53052e9c57ed27daf8e1dfc95bc2cc198825c7aa807cc6c1",
	8:   "1c635f68a58c3fa292788728f4bcd7baf853d50cc5a785531a55d4ddfba74ceb",
	9:   "597f4eca9c3848f6fcd205607ffa8eaecf1b25421e1020a848552ad3ddc67717",
	10:  "52a9509b7b702f1cb2a53f4adee021e8b5c63a89889a7af204e4346fb3048408",
	11:  "3a96499192e3f297bdcc616574372a8f92a7fbaae5d3fb154cce63dd8f0d2403",
	12:  "82ccb62a05031222df5cbb0d8d1ddf27cb899321666036730962107671666664",
	13:  "21f4a46c9362fbfacc6df2d7aa188c793500e7c00250fe7c8d66384b71444de1",
	14:  "dde687b9200dab2fa39d99077acc1268f6d0a79698c96fcc0bcd99977ceb5992",
	15:  "e25173663ca4793fac695bf8ff82cfe5222b8c2a3abeda394d8c1dbf1714dc2d",
	16:  "a8cd627f462dc92c00d2e95f6206665cf60fe61604565109ee7270e7daf35c92",
	17:  "8e0d71ff554ea857c1c9bfcef4bfe557b54a4b970826e5dbb5e862032b928950",
	18:  "5dd4ca2db835841a25fe863665bcd5758e6fb5901322e92f355cbbaac7a4e3b6",
	19:  "2c628ae375577bfe3487f9976c374c9a05fb39fe813cb485ad5bff50c3f70ced",
	20:  "da5ae1d5d4f46ae70eca368354633f99945f25ce9783a73990b1e1f2b9e54446",
	21:  "3e2dad7c12dc2e30a20ad57cd8a0deddf87a8c8a323b85b7f9a0fd0fc2686bcc",
	22:  "d5f43944936e135585d55ff659757f2908256a571212c0857cc9a2fb3b5832ac",
	23:  "3b958e5766162c85df7941ae502b4346a50c9ef3017cb418194f8d0d6db17937",
	24:  "3b3dcb892c2e1de2a9b156a0cd8ba7b63b2fff61bdc54f81a6e2e2c2bed61015",
	25:  "b0da897be1e98672d0d09b884da11186435b2388dcb1aade8507f0e391651559",
	26:  "03486ede0357637b89b229b00dd7c8a4e14c7344dcfa2b371389cac46ad17aa5",
	27:  "84705f03eabe60bb8cc8356a602a7d5702ed6e81fc83572c9e6b03820bb18b31",
	28:  "e2d545d270cdc5fc680c7a9a33ebfcb34277222355f4f0fbb0bab25f097e846d",
	29:  "acee2be60372d2e20eb93f4bf82c977b1e2779b332ea53c7b24915676ec7ed4e",
	30:  "7ada3743d98a62c5811cc039d29e0decb50bec6679c4309045958b98b29de7aa",
	31:  "869d133d431dd8cb688e7493ba3eac9e544ef80655322c29ba812a4e1092ecae",
	32:  "b2a2e82f8ca907b689b13a712bfad32bdb8722dda5c6b0c85ab87e7c215f6bb5",
	33:  "8c6aacad9dcfc60b5479304218a3bd872676861d0c76c8fe3b1621bbaa320f38",
	34:  "ff09fa3c8368cf53c1376c9f569817964ef48894065e19a2ecdb475eec363175",
	35:  "884684e8b251f92672c21a0b9147c356b97421323967c16325da2628c6446e2b",
	36:  "e625b0a27efd1ba610786d9e99478fde2aac4e6c9dfd38b5427cec74e5d1d050",
	37:  "817db319e0499188e3f7551111c7c82303158996b5b3480e2a8eb3e048e4e947",
	38:  "cec3d0aa7b44b70e8840be3792612ae7f43782d41e550b401c3d9df90c8eddf3",
	39:  "f90e23151b94431a246b6e850ae63d0bd2f77fc8566ce46b3468b45355e27a6e",
	40:  "72a6da2022f6f94bf6d15e871c2ff4e954f85c8b809caad0ac37ddb6d6ff8fa6",
	41:  "176f984dcbd5182772c65c41bf420c69c38fb962c412e5a1d7d81c3cab522931",
	42:  "bc8b670189b3721ecad77a320764be17a2f489952a9b95c59293edc58f7bd1f3",
	43:  "d2146fa54d30638cecf4af8c6668fa4245bf8f9b1c8c84b11ef17ff0a97e9fff",
	44:  "69e0cef2bc64d267c000a6145fe965da7b443889b23e6f6caf9a57ffff12bbd7",
	45:  "00bdfb99c0bd3b7fda474f1a52d17f98fbdb60abb46b4828e3a62a377e609437",
	46:  "cf1ab4e225d24fd2f4ad7eead1d42cc8b1657aed3ab29a9172379c5d6964430c",
	47:  "70cc14c8e38b51672f7a9ec79f6a97f6966709f22b0182b26487394e5ed3a877",
	48:  "7edd5532d9b71a38c3fdab7fb0b42446fa7e9c419ae54e7ddcf209ff8403e527",
	49:  "af3ba93674bc12d5dfbaf3eb03798d90bd2ed5eccd745de7d16124e423df860b",
	50:  "ae0ffaf36654e8e0cc2412df9c36dd620e3629c6c3da868495c8b703bdd347de",
	51:  "20144f19b1c04b536ece21973e869e3afd49dad181b74a416431097fe9f91bf1",
	52:  "e11d7106700f8a15534fe01dc7b9e6627eff62885512b3a700e784389f7a5fcb",
	53:  "8eb1e88fe5dedd3c8b38cec0428d6bb32fd26af5cd0229dbfbcb21aeeb27f167",
	54:  "5aabdba4766c125a7d213f6c744b917f76dc8fc6f5464bec52fccc0c10acf61a",
	55:  "4d919a6b6dea8bffcb1e68f5fa5d1ada99c63ad8e11f987a173c995dd1193424",
	56:  "a3776ef297f1483886c25f43cca7c5a45d583fb5313fd5558a52f3f626adc0d2",
	57:  "bf38666d00cf270df3fd3fce5a4434534f528d1e321e1792922c21085753d622",
	58:  "7adba3e47be19a7ed8bb93770b4e24bbf0841038e43e5a2f1313008a1fddeb3e",
	59:  "be6d82358e20a56a6d60a1dd19ef704680c751d852b72802550645addb4b2679",
	60:  "a017e5acdacffb21c2d3cabd66c626421adede4efa6ad0c0659849930badc3fe",
	61:  "c63f1e56cbeb768fb13ecb90e7742c3ee5f1f5593d024fba841a8bf658576d80",
	62:  "cde89114672a15d38779d254edfaca11b0e5195d1d0042c3e02a7b2a7b8aee14",
	63:  "9f84e0ca9e1b0db6244550f60d4e27101213ef1d552702a083c489e65d6c8522",
	64:  "716f94fba77ccb7d700be25364db524a573ee14e6331e8da544dac91347cb51a",
	65:  "e20c5fdd2febac98080a76de3b0ace8c4f4ca2fc41c69b2e3bff9944f5b5bb3e",
	66:  "cfea6d62252774dd6ed9a31cc46e78ec67d5fa73192972c6550ecaf0d8797223",
	67:  "d52b49e194a9e6d1432f25eacbd514362de6d5a66cd38856c1a5145bf5e342f0",
	68:  "667af868eb56c6072fcc61774ef96cabbdcc4232ae865d02842e89b61f6ff521",
	69:  "4dad6ebdf4fd3843b5e4fd712b8cf12bd6c485c47f849a6afa64eb9b71a58186",
	70:  "356020c4a8afb27a6c51c0495f4520cdb39ec8bcee8d129b23a7681eae1c2010",
	71:  "b61e2714f02e3807991cd4f0217d3a28f2efb69f5ae050b3308049c278a79b5a",
	72:  "ef1097684cfbecc7d1259e6bc6782cff9ab6b03ac517affe00f6b4d50e7a0021",
	73:  "82babe0fe90fed0aa76c154b862eb67f07f7d2ead5f5d6d0b13421ff6468d008",
	74:  "8937ffddb9607277c4978db5a2c54d4de273b27ed526b4eb32cd0f40afd8a8df",
	75:  "a297a3b2d404439ca3ed67118dceeaf79529eebf711488e8fcdfe59b8886eadb",
	76:  "fc67f3b843dd22bfd5596dc92cb65016284d51ed073992fe17ef012713642a8e",
	77:  "ed9705f87dfd12151fee08b561a4fda0aab2b417eefb9f3a464a0df48ba38ea2",
	78:  "f7016557eab96f2e237195292650610943036e5d0d01760475e2c789602858e3",
	79:  "cd3128215274c801fb6571303f686e555ba21ae345d7c5b748c32abd05b74a7a",
	80:  "3dd6ac0598bbd2838bbb97e39387f5d8bad391413fe476fa343055985c29f4e9",
	81:  "6fe97e3e7296a926a67d7afa3162b56811fdaf4df02e27fcc61cb39df2f3d7d6",
	82:  "0f709152ae1a2d909aa5393755015c582167dd4f4ba8f5d90f5f499b89a70a1e",
	83:  "8e1f3c7b21e1f8bc10a88a619e093573ce0888b206524b315d82771f42411c40",
	84:  "62c3db8c83d5f18331ac2c4d9f672e9039673754e07705b2afca3a8ecb1fb4cf",
	85:  "8da52c10931769fcef646e1d22282ac5e4e6fd30a713c12a31dc7dd110f98775",
	86:  "b738613e22f58c19765bb274d76252f8a0caaa7f042f9a527558e43cbdbec705",
	87:  "de62a17894a2960cfd0068d06a354bc7951a8a108d1066de09b4781493b2e321",
	88:  "003119573bfd4a166611c5b74c38ca9f506476aa0d084d777dc2d1093535b474",
	89:  "9e345a3779d071bd0bbd52830bad3fb7cbfc3663a54f8b1b9ba72e97a4b188e5",
	90:  "e54bcaddf5689fd3009ae7cba6d1e949e2cedd76a2c2d72c44b8c87541bfe92f",
	91:  "a2bff58803b79588a9d4f98d8cc60f30928982153f6e5ceaed7d3f86bb7914eb",
	92:  "502e02dfecbc8f7ce8162864bca6ecb5c78897212dc183af728398e4e57074b8",
	93:  "d3e01a5695ca8003f34411f06a835929e024f8e18c9a1aa707272a59b78b21ed",
	94:  "24d49c128978a6d997e4494c172b5c82f5178a91c6ec9297fe6175ea1012895b",
	95:  "40a9f9e78942bdc091273d7753ad42a9719029da956848c5fc1813fd033fe6e5",
	96:  "21f69fb2f6c6ee0594ba25bd64e6926e8c4d5355ad713973222dc457dd866589",
	97:  "7345898782c34d7d6a8b7441c673280d32a1e8f37683a81b69e0f3f269586047",
	98:  "a882d543ba62301079af8be6df8d0518e79cb43da3c96c625e844213aac198b3",
	99:  "fc098a7b19e34080dfa58293d5316f11e3f59a06da71fc0ba367418c1c1b2f1a",
	100: "f7a61b09f48c49eb26395368eaa6d83934455ccc8f3b193b066a755134b7db77",
	101: "fcf2b91409dbc36859fa96a32097cf4eccb846f79aef5025051497501274f814",
	102: "c4e313d1bbb4bd438a67d62a1e64ff0505abc36cd9c909000031138a61bfc1fd",
	103: "721d865c7442e1dd9f191792e5a173fc8ed0e6cebc3ce9234df3fbca286cea75",
	104: "89b4d182740391a0a5a09e6486d6ebcf6835618489416c676d4eead8293f7a98",
	105: "8715a1155e5705e662cc9a48e411cd753fbcce062bc10a111e2ea46d6a5af5eb",
	106: "fb339b126c0088fa17fb23b859f6508a33bcde4487ce60edbc88350bd1cca7b4",
	107: "865b15cacf6485e40320b23c8274b2cd36ddcb0fa5b4a8679063c55f041a9a81",
	108: "8cab35b7d4f4014f1128bdccc5667a53cb295380d576484bc77fe35063dc0a73",
	109: "9e8afb7d3d8eaf6c838c22f4a9e0d5ce4b2428dd593a9a29d8ed15a338442245",
	110: "c00d2b31157deded7bf9fec5e1afa104b30cb48a8a773c016db783968a3d707a",
	111: "92f9e8f6f9b6fb353b42060d3711f3d61c6c100133af4a9624455c1bb6456b1f",
	112: "9eb31b146a3cb8554fd58708e722a1cdccd50284752b74e2476a6b43b1bf501c",
	113: "46f6f46f6a1a4658469b8b2f4d11edc115befce70ae286f6ed1c8c92bbfa456f",
	114: "52155a595611c419336940242cdd81ee5af8d16d77b0ac5effdd0d4ed332e29d",
	115: "783442522306558e289db1eb9522aef50d816726874e27c22c3ec30b12c133d1",
	116: "429e50a682e6a2f57260c45169e2e5253410c7472f8e46a372cda621eb27ba30",
	117: "0f2e1d71b8a94f51faa583eeca4ebc0c94f483c449d04cc9e0134659358eb8af",
	118: "22b545215875cfffb5f18620ef7e1fc65a8fdfa44e115278999b21868d241442",
	119: "5db76948529b0942e8cd3e849e3b13de03dd709b3fc2c98a5a4336f5d29f479a",
	120: "6f8135b30c13ac2955bd414b401b1907dc6895dab353fd7551e7b3965e04bc91",
	121: "60d3f3c51d05e723623b4892fa27319b155033495467df1a9f94d6f1885c7ea7",
	122: "ef0a4bddba6329f014765d26647ef5ea9126053db7182c67083e3f8a55ad6d51",
	123: "0191d664f3ad25931bb027585ed881b5dc21a732ca01518e01bdda4e7af0cd0c",
	124: "c143a7a80f2796a31155d3aec4ad131cfeee73dbf060b6ad1d9f08dcc5db05d0",
	130: "f68bb9bf87c1c5fad8562c5639436c74cc4b90705d6d6aecfcd97ffeff6b72b9",
	131: "16790fa98329e152781011a1e270b99ee09abc26230ad898a0b1b0a64ed9fa56",
	132: "a4835f1c0eb48d61cfc6b86ed28ea89999e9e2cc8674ebd8ccf24abfe8686c33",
	133: "c8185ba4264e31dc1fd83baf76cf358c68b3fe8742eb6299dd06c440364671e8",
	134: "a6f045d69f27339c4289769f1c1f120dc68b753a4c59db9f0d4f5caeb4ba38d9",
	135: "d08226242ba3935284e0d8a2acbff4201d002de85bb3fa353734a7343130d903",
	136: "e1570835827f3383e6428a7f53415ae7b08ddca239ac71d56990a54b6288f86b",
	137: "1e9c64bc915a02c775ce40c59368d89e89916ce6f6736b67f287fce90cf94f5e",
	138: "e2c5f81e72b3f652f9140a069afea411a303130983f5f5647838450ef1cb0cf4",
	139: "5b8adaf4781446f24c1eef068807ebe26f5e85c2223b42a16a1292f8165b035c",
	140: "12ad53dabc1965ad1d51c37879307d8f9ad30790447f35bc8466307d2d4a9e09",
	141: "947f0cda8d47c33a5b0b9ca68fbc0f6767054435a3ca8bb9ac9d9246e643323c",
	142: "9ec7a91ff99b89ceef85b4b2af149763105f923c9ae5058133023d1cd27af032",
	143: "45c9a18032f282b6465e5867edce1c69cd42c4b32a52c495e80584ec91fd5f57",
	144: "1000ba3c2bffd21ce6c89ebfe39a76ad0eecba4460485d529161287c54cec025",
	145: "2d0a54f6a361b1670d8f08c81361b1c2f118717e647675b0a3fc07e909433a73",
	146: "8dea80c24a3df6821ff503d3a4e43b2dca1a2c5543b2bdfd82aac0708b57eeb7",
	147: "7f35578ab5bd0458a1f218051dda79d12af3441c9b4ffa172d9ca3591fa98d45",
	148: "5e1c539e9d53cc10a6bf87a36332f8f1c4df269cfdcab4138dfa3e621b6c8456",
	149: "8c287e72e0d5376a8b4a81265634de01613a8795473a0df018a01820cf05dc51",
	150: "9eae23f4ec5ebcc8636468d84bb19c52b1f11f1dfeda85d99c87d9737989f198",
	151: "89955ca5a688defa878b44b4008a8e36bcf605b2ceb2ba7cb9dddef6f3f5ee96",
	152: "bbd81c213bc3c5187812ee5a280fed3f0cbabead1b034111c15c9d52be7a7d9a",
	153: "18d43997d3fb9169e25afab8d24f7945b5b97532cba1c8d1b23b29c51bec81c0",
	154: "e9de0fa83714d0871072fac3d670cdd67dabd25cddb7dc5d00b9456a95e12e43",
	155: "f4188825143ba224eda2a255bc5c98adc8433b57d68d74ac7addf5d411af054b",
	156: "d429a31ddba11e90ebe119ee90a13257a65a7fc28fe34f0a9bd1adc74e8ce256",
	157: "d7fe9c3bfd445c8f6dff166146703ed20e2c647c510ae840a756ebec401d7b81",
	158: "5dc643ff16738cbb4077e76e7499adfce8ac2a3d617a39d0ac426075c92d1d05",
	159: "a1c2ec53da8bee63f97d51d5d1ad0619a033eda172fb220d32f732b394b29f6e",
	160: "16954d90b22f0c54bfcfa71a6ba763d18ce5cecf38f24b8774d54d15cf4f9b02",
	161: "9dfa7dca753b02f695b1c78cd92388ea0c3f0d5ba1073774f07cc52904899b6d",
	162: "e03362d8a7bb3f0ebbdbea830990705ca4f35c9323abdd6ed225b677f373aa77",
	163: "a691a7e79d864d1ad839e36c7cec6686d2fc283da607e4005ce075286bc085a8",
	164: "837f2275c6d8856c076b45f9e08a549312798a720af64f725a3da5fd46c50b6f",
	165: "5959f8e115bdd5f69407fabba62f885847ea795e29bc8ffc020187e8faedda7a",
	166: "7cb551db9aaca6e6610f1f5d5a6c07d853146f8daa0e53ca25521430b5e4ec78",
	167: "697adac4519f9358d815ee94b9bbbc94d148b36881f2257c1bf3e9f25e1a2d51",
	168: "ad03ed5b9b7819854d95897a1669668473912c8d09bd92427da7efd24b6b83d4",
	169: "6053c49a1bda7884770a164616c3ff27c54ef76ca7e925a55937c2fb75715c19",
	170: "203f835dcbfb67d311eae2f89e2e498b5e3bd927758af362a6fb12889b322eae",
	171: "c460990112bb2ef4311619af14111dae45e8bd3b1ae8b336448cd7d621f41c04",
	172: "e5cde7e4075ebdf9846dbc55bb863aaf17dbc7704593b8601142426598fa7654",
	173: "d2eedfd8c6f023a565a6407dc99e94aa290276d8c2f302deca5cbf7315080592",
	174: "65f1f0740479a97fb74dbf6b157bf60b2a49c8e1cec52567ca7cc7dd4a7801ff",
	175: "b27dd690b1c356a0c9764916102110993f16fb4e713caa99719f4449c362594a",
	176: "fdc3e14c2c1d00b2aa4fd6958feb4399442a3d2de72d287e93b9d8ede6365509",
	177: "745b9eea27e625ec73aaf1f72a861fb3840f6b1976d3166769537ebd81db7330",
	178: "9b24c52f5b7cd5920f27021f090b0fb28c6e920108b40d22dfd9998d72709014",
	179: "ef6aac5920d67692edcf778c6a9e2cbccd346f63eb8a17a40f346401b48a033e",
	180: "4aa2600f26f9c86289ff6e05c2879b4459ebc0cda7c9e20a5364cb566d6a4165",
	181: "3bf53462669e49e37b0a8f2cab644ab0c77d30736f14d7a60c85aedb1e2a957f",
	182: "cdbdb14b3226417105f03c9474c8461f906de3d1534a91aca3c72c1c65d3c7e0",
	183: "6bb54edc9eed2184772fa872e9da60b9cdcd527337f7bc4f4ff64818f1e49ec9",
	184: "2e4cfcb68beaa43b1d932f7d6097cfe5e79f084409487b1114653d32f0e6cffd",
	185: "4086d0bfb06af48fe95f1b95d012adba26e317fd7205fab90a6cb3cb77e1a9b9",
}

// shippedMigrationProblems is the check behind TestShippedMigrationsUnchanged,
// split out so its three failure branches can be exercised against
// synthetic input (the real embedded set can't have a file removed at test
// time). It returns one message per problem, in on-disk version order and
// then pinned-but-missing order, or nil when everything matches.
func shippedMigrationProblems(migs []migration, pinned map[int]string) []string {
	var problems []string
	onDisk := make(map[int]bool, len(migs))
	for _, m := range migs {
		onDisk[m.Version] = true
		got := MigrationChecksum(m.SQL)
		want, ok := pinned[m.Version]
		if !ok {
			problems = append(problems, fmt.Sprintf("migration %s is not pinned: add its MigrationChecksum to shippedMigrationChecksums in shipped_migrations_test.go — it is frozen from the moment it merges (ADR-0100); got %s", m.Name, got))
			continue
		}
		if got != want {
			problems = append(problems, fmt.Sprintf("migration %s has changed since it merged: migration files are frozen the moment they land on main (ADR-0100) — revert it and append a new NNN_*.sql instead (pinned %s, got %s)", m.Name, want, got))
		}
	}
	versions := make([]int, 0, len(pinned))
	for v := range pinned {
		versions = append(versions, v)
	}
	sort.Ints(versions)
	for _, v := range versions {
		if !onDisk[v] {
			problems = append(problems, fmt.Sprintf("migration %d is pinned in shipped_migrations_test.go but is no longer on disk — files are never deleted or renumbered (ADR-0100)", v))
		}
	}
	return problems
}

// TestShippedMigrationsUnchanged fails CI on any statement-level change,
// deletion or renumbering of a merged migration file, and on a new file
// that was not pinned (ADR-0100).
func TestShippedMigrationsUnchanged(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range shippedMigrationProblems(migs, shippedMigrationChecksums) {
		t.Error(p)
	}
}

// TestShippedMigrationsGuard_Branches proves each failure branch of the
// guard fires on synthetic input, and that an intact set is clean — so a
// regression in the guard itself can't pass silently.
func TestShippedMigrationsGuard_Branches(t *testing.T) {
	a := migration{Version: 9101, Name: "9101_a.sql", SQL: "CREATE TABLE a (n INTEGER);\n"}
	b := migration{Version: 9102, Name: "9102_b.sql", SQL: "CREATE TABLE b (n INTEGER);\n"}
	pinned := map[int]string{9101: MigrationChecksum(a.SQL), 9102: MigrationChecksum(b.SQL)}

	if got := shippedMigrationProblems([]migration{a, b}, pinned); got != nil {
		t.Fatalf("intact set must be clean, got %v", got)
	}

	commented := a
	commented.SQL = "-- explanatory note added later\n" + a.SQL
	if got := shippedMigrationProblems([]migration{commented, b}, pinned); got != nil {
		t.Fatalf("comment-only edit must be clean, got %v", got)
	}

	edited := a
	edited.SQL = a.SQL + "CREATE TABLE a2 (n INTEGER);\n"
	got := shippedMigrationProblems([]migration{edited, b}, pinned)
	if len(got) != 1 || !strings.Contains(got[0], "migration 9101_a.sql has changed since it merged") || !strings.Contains(got[0], "append a new NNN_*.sql") {
		t.Fatalf("statement edit: got %v", got)
	}

	c := migration{Version: 9103, Name: "9103_unpinned.sql", SQL: "CREATE TABLE c (n INTEGER);\n"}
	got = shippedMigrationProblems([]migration{a, b, c}, pinned)
	if len(got) != 1 || !strings.Contains(got[0], "migration 9103_unpinned.sql is not pinned") || !strings.Contains(got[0], MigrationChecksum(c.SQL)) {
		t.Fatalf("unpinned file: got %v", got)
	}

	got = shippedMigrationProblems([]migration{a}, pinned)
	if len(got) != 1 || !strings.Contains(got[0], "migration 9102 is pinned in shipped_migrations_test.go but is no longer on disk") {
		t.Fatalf("deleted/renumbered file: got %v", got)
	}

	renumbered := b
	renumbered.Version, renumbered.Name = 9104, "9104_b.sql"
	got = shippedMigrationProblems([]migration{a, renumbered}, pinned)
	if len(got) != 2 || !strings.Contains(got[0], "9104_b.sql is not pinned") || !strings.Contains(got[1], "migration 9102 is pinned") {
		t.Fatalf("renumbered file must report both sides: got %v", got)
	}
}

// TestMigrationChecksum_IgnoresCommentsNotStatements pins the property the
// pin above relies on: a comment-only edit to a merged file is NOT a
// change (so explanatory comments can still be added or corrected after
// the fact), while a statement change is.
func TestMigrationChecksum_IgnoresCommentsNotStatements(t *testing.T) {
	base := "INSERT OR IGNORE INTO permission_actions (action) VALUES ('x');\n"
	t.Run("comment-only edit keeps the checksum", func(t *testing.T) {
		commented := "-- added after the fact (ut-docs#0000)\n" + base + "  -- trailing note\n"
		if MigrationChecksum(commented) != MigrationChecksum(base) {
			t.Fatalf("a comment-only edit must not change MigrationChecksum")
		}
	})
	t.Run("statement edit changes the checksum", func(t *testing.T) {
		edited := base + "INSERT OR IGNORE INTO permission_actions (action) VALUES ('y');\n"
		if MigrationChecksum(edited) == MigrationChecksum(base) {
			t.Fatalf("a statement edit must change MigrationChecksum")
		}
	})
}
