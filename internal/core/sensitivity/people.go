package sensitivity

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// The lists of words.go tell a table about people by an English name, or one in a few other languages. This file tells it by its columns as well, which are in English in very many schemas whatever the table is called, and by the words that most languages have for customers, users, employees and the like. A table of shops or suppliers has a name, an address and a phone too, so none of these says anything.

// The entries of signsOf are whole words, or with a * how the word begins. One in a script that is written without spaces may stand anywhere. Accents and capitals do not count.
var (
	// partsOfNames are what only a person's name is made of.
	partsOfNames = signsOf("first name", "firstname", "last name", "lastname", "surname", "forename", "given name", "family name", "middle name", "maiden name", "fname", "lname", "full name", "fullname",
		"apellido*", "vorname*", "nachname*", "prenom*", "sobrenome", "cognome", "voornaam", "achternaam", "fornamn", "efternamn", "fornavn", "efternavn", "etternavn", "etunimi", "sukunimi",
		"imie", "nazwisko", "prijmeni", "priezvisko", "prezime", "priimek", "vezeteknev", "keresztnev", "prenume", "soyad*", "vardas", "pavarde", "uzvards", "eesnimi", "perenimi",
		"фамилия", "отчество", "фио", "familiya", "fio", "прізвище", "піб", "фамилно", "επωνυμο", "ονοματεπωνυμο", "eponymo", "epitheto", "onomateponymo", "氏名", "姓", "xingming", "shimei", "성명", "اللقب", "שם משפחה", "mishpacha", "ho ten", "hoten", "pib", "नाम उपनाम", "خانوادگی", "khanevadegi", "nama lengkap", "นามสกุล")
	// ownFacts are what is known of a person and of hardly anything else.
	ownFacts = signsOf("birth date", "birthdate", "date of birth", "birthday", "birth day", "birth year", "year of birth", "dob", "geburt*", "naissance", "nacimiento", "nascimento", "nascita", "geboorte*", "fodsels*", "fodelse*", "fodt", "syntyma*", "urodzenia", "narozeni", "narodenia", "rodjenja", "rodenja", "rojstva", "szulet*", "nasterii", "dogum", "gimimo", "dzimsanas", "sunni*",
		"рождения", "народження", "раждане", "rozhdeniya", "narodzhennia", "γεννησης", "gennisis", "生年月日", "誕生", "出生", "生日", "생년월일", "الميلاد", "tavalod", "לידה", "जन्म", "janm", "ngay sinh", "lahir", "วันเกิด",
		"hire date", "hiredate", "hired", "marital", "ssn", "social security", "passport*", "personnummer", "pesel", "cpf", "bsn", "cnp", "oib", "паспорта", "身份证", "aadhaar", "nik")
	// logins are how a person signs in, or a machine does.
	logins = signsOf("login", "username", "user name", "password*", "passwd", "pwd", "last login", "contrasena", "mot de passe", "passwort", "kennwort", "benutzername", "senha", "gebruikersnaam", "wachtwoord", "losenord", "anvandarnamn", "passord", "brukernavn", "adgangskode", "brugernavn", "salasana", "kayttajatunnus",
		"haslo", "heslo", "jelszo", "parol", "lozinka", "sifre", "пароль", "логин", "κωδικος προσβασης", "パスワード", "密码", "mima", "yonghuming", "用户名", "비밀번호", "المرور", "סיסמה", "sisma", "kata sandi", "mat khau", "รหัสผ่าน")
	// notPeople are of machines, which sign in as people do, and of animals, which are born as they are.
	notPeople = signsOf("mac", "mac addr*", "hostname", "ssid", "port", "firmware", "species", "breed", "especie", "espece", "specie", "razza", "raza", "tierart", "gatunek", "порода", "品种", "品種")
	names     = signsOf("name", "names", "nombre", "nom", "nome", "naam", "navn", "namn", "nimi", "nev", "nume", "ime", "jmeno", "meno", "ad", "adi", "isim", "имя", "им я", "име", "imya", "ονομα", "onoma", "名前", "名", "명", "名字", "이름", "اسم", "الاسم", "nam", "שם", "shem", "नाम", "nama", "ten", "ชื่อ")
	// people are those a table is about when its name ends in one, or whose name a column holds.
	people = signsOf("customer", "client", "patient", "employee", "student", "driver", "drivers", "teacher", "doctor", "doctors", "player", "players", "artists", "voters", "owner", "recipient", "consignee", "addressee", "guest", "kin", "staff", "attendee*", "participant*", "teilnehmer", "deelnemer*", "partecipanti", "uczestni*", "ucastni*", "участник*", "customerlist", "userlist", "customername", "clientname", "payslip*",
		"cliente", "clientes", "usuario", "usuarios", "empleado", "paciente", "alumno", "socio", "socios", "profesor*", "conductor*", "huesped*", "jugador*", "inquilino*", "destinatari*", "propietari*", "nominas",
		"kunde", "kundenstamm*", "mitgliederliste", "kundregister", "personalstamm*", "kundenname", "patientenname", "mitarbeitername", "schueler", "mieter", "gaeste", "gast", "fahrer", "lehrer", "aerzte", "spieler", "spender", "ansprechpartner", "empfaenger", "besitzer", "halter", "lohnabrechnung*",
		"clients", "utilisateur", "employe", "salarie*", "adherent*", "eleve", "etudiant", "joueur*", "chauffeurs", "conducteurs", "locataire*", "enseignants", "medecins", "destinataire*", "proprietaire*", "bulletins paie", "bulletins de paie", "fiches de paie",
		"funcionario", "aluno", "professores", "motorista*", "hospedes", "jogador*", "pessoa", "doadores", "holerites", "medicos",
		"clienti", "utent*", "dipendent*", "pazient*", "persone", "student*", "soci", "autisti", "medici", "iscritti", "personale", "ospiti", "ospite", "intestatario", "inquilini", "giocator*", "proprietario", "proprietar", "buste paga",
		"klant", "klanten", "klantnaam", "klantenlijst", "ledenlijst", "gebruiker", "gebruikers", "medewerker", "medewerkers", "werknemer*", "patienten", "leden", "leerling*", "personen", "gasten", "huurder*", "donateurs", "spelers", "artsen", "docenten", "chauffeur", "eigenaar", "ontvanger", "loonstroken",
		"kunder", "kundnamn", "kundenavn", "anvandare", "anstallda", "medarbetare", "patienter", "medlemmar", "elever", "personer", "forare", "larare", "gaster", "bruger", "brugere", "medarbejder*", "ansatte", "brukere", "pasient*", "medlemmer", "larere", "spillere", "agare",
		"asiakas", "asiakkaan", "asiakasnimi", "asiakkaat", "kayttajat", "tyontekij*", "potilas", "potilaat", "jasenet", "henkilot", "opiskelij*", "oppilaat", "kuljettajat", "vieraat",
		"klient*", "uzytkowni*", "pracownik*", "pracownicy", "pacjen*", "osoby", "czlonkowie", "czlonek", "uczniowie", "uczen", "kierowc*", "lekarze", "nauczyciel*", "goscie", "gosc", "odbiorc*", "wlasciciel*",
		"zakazni*", "uzivatel*", "pouzivatel*", "zamestnan*", "pacient*", "clenove", "zaci", "studenti", "ridici", "lekari", "ucitele", "prijemce", "majitel*", "korisni*", "zaposleni*", "kupci", "pacijent*", "stranke", "uporabni*",
		"ugyfel*", "vevo", "felhasznalo*", "dolgozo*", "munkavallalo*", "beteg", "betegek", "tagok", "tanulo*", "vasarlo*", "utilizator*", "angajat*", "membri", "persoane", "elevi", "soferi", "musteri*", "kullanici*", "calisan*", "personel*", "hastalar", "uye", "uyeler", "ogrenci*", "ogretmen*", "surucu*", "alici", "kisiler",
		"kliendid", "kasutajad", "tootajad", "lietotaj*", "darbiniek*", "vartotoj*", "darbuotoj*",
		"клиент*", "пользовател*", "сотрудник*", "работник*", "пациент*", "студент*", "учени*", "покупател*", "получател*", "водител*", "врачи", "служител*", "владел*", "користувач*", "співробітник*", "працівник*", "пацієнт*", "клієнт*", "учні", "klienty", "polzovatel*", "sotrudnik*", "rabotnik*", "patsient*", "pokupatel*", "spivrobitnyk*", "korystuvach*", "otrymuvach*",
		"πελατ*", "χρηστ*", "υπαλληλ*", "ασθεν*", "μελη", "μαθητ*", "φοιτητ*", "pelat*", "ypallil*", "astheneis", "mathit*", "foitit*", "christes",
		"顧客", "会員", "社員", "従業員", "職員", "患者", "利用者", "宿泊者", "所有者", "受取人", "注文者", "ユーザ", "学生", "生徒", "給与明細", "kokyaku", "shain", "kaiin", "kanja", "客户", "顾客", "用户", "员工", "职员", "病人", "会员", "成员", "学员", "司机", "医生", "教师", "收货人", "收件人", "工资条", "kehu", "yonghu", "yuangong", "huanzhe", "huiyuan", "xuesheng", "고객", "회원", "직원", "사원", "환자", "학생", "사용자", "수령인", "수취인", "주문자", "소유자", "sawon", "급여명세",
		"العملاء", "عملاء", "موظف*", "مستخدم*", "مرضى", "طلاب", "العميل", "الزبائن", "المستخدم*", "الموظف*", "المرضى", "المريض", "الطلاب", "الطالب", "الاعضاء", "الأعضاء", "السائق*", "المالك", "المستلم", "مشتری*", "کارمند*", "کاربر*", "بیمار*", "moshtari*", "karmand*", "karbar*", "bimar*", "daneshju*", "לקוח*", "עובד*", "משתמש*", "מטופל*", "חברים", "תלמיד*", "סטודנט*", "lakochot", "ovdim", "mishtamshim",
		"ग्राहक", "कर्मचारी", "मरीज", "रोगी", "छात्र", "सदस्य", "grahak", "karmchari", "marij", "rogi", "chhatra", "wateja", "wafanyakazi", "watumiaji", "wagonjwa", "wanafunzi", "wanachama", "pelanggan", "penerima", "pengguna", "karyawan", "pegawai", "pasien", "siswa", "mahasiswa", "anggota", "khach hang", "nguoi dung", "nhan vien", "benh nhan", "sinh vien", "hoc sinh", "thanh vien", "ลูกค้า", "ผู้ใช้", "พนักงาน", "ผู้ป่วย", "นักเรียน", "นักศึกษา", "สมาชิก")
	// notNamed are those that often stand for an app, a team or a piece of software, as in jdbc_driver or a column called owner.
	notNamed = signsOf("client", "driver", "owner", "staff")
	// kindsOf are in the names of tables about kinds of people, such as tipo_usuario, or about something else, such as oauth_client.
	kindsOf = signsOf("oauth", "media", "equipos", "equipamentos", "dispositivi", "dispositivos", "客户端", "tipo", "tipos", "type", "types", "group*", "gruppe*", "segment*", "app", "typy", "categor*", "grupo", "grupos", "groupes", "gruppi", "roles", "perfil", "perfiles", "perfis", "区分", "種別", "分類", "类型", "分类", "等级", "유형", "등급")
)

// signs finds words in a name that folded has made.
type signs struct {
	anywhere, atEnd *regexp.Regexp
}

func signsOf(entries ...string) signs {
	var whole, starts, parts []string
	for _, e := range entries {
		start, begins := strings.CutSuffix(e, "*")
		first := []rune(e)[0]
		switch {
		case unicode.In(first, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai):
			parts = append(parts, strings.TrimSpace(folded(start)))
		case begins:
			starts = append(starts, strings.TrimSpace(folded(start)))
		default:
			whole = append(whole, strings.TrimSpace(folded(e)))
		}
	}
	var forms []string
	for _, of := range []struct {
		entries       []string
		before, after string
	}{{whole, " ", " "}, {starts, " ", "[^ ]* "}, {parts, "", "[^ ]* "}} {
		if len(of.entries) > 0 {
			forms = append(forms, of.before+"(?:"+strings.Join(of.entries, "|")+")"+of.after)
		}
	}
	all := strings.Join(forms, "|")
	return signs{regexp.MustCompile(all), regexp.MustCompile("(?:" + all + ")$")}
}

var (
	hump     = regexp.MustCompile(`(\p{Ll})(\p{Lu})`)
	noLetter = regexp.MustCompile(`[^\p{L}\p{M}]+`)
	barred   = strings.NewReplacer("ł", "l", "ø", "o", "đ", "d", "ı", "i", "æ", "ae", "ß", "ss")
)

// folded is a name in small letters, with a space around each of its words and without the accents of Latin, Greek and Cyrillic letters, so AnställdID is " anstalld id ".
func folded(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(hump.ReplaceAllString(norm.NFKC.String(name), "$1 $2")) {
		if unicode.In(r, unicode.Latin, unicode.Greek, unicode.Cyrillic) {
			r = []rune(norm.NFD.String(string(r)))[0]
		}
		b.WriteRune(r)
	}
	return " " + strings.TrimSpace(barred.Replace(noLetter.ReplaceAllString(b.String(), " "))) + " "
}

// Kinds are the words that say of a column by its name alone that its values are kinds of something, those a filter names most first.
var Kinds = strings.Fields(`status state stage phase type kind category priority severity currency country region method level tier plan mode outcome unit grade rating size colour color format language locale
	environment env platform os browser carrier department role
	st sts stat typ cat ccy curr sev prio lvl flg flag
	estado tipo categoria divisa pais moneda prioridad statut etat categorie devise pays priorite zustand kategorie waehrung prioritaet situacao moeda prioridade`)

// sharedBy are what more of a table's people have in common, so that a group of it is about many of them, though its values are not kept as those of Kinds are.
var sharedBy = strings.Fields(`city town ciudad ville stadt cidade citta segment industry sector source channel group class team company branch store brand gender sex year month cohort campaign reason score active enabled`)

// ownWords reports whether a column of a table about people may hold something of one of them, a name or what was written of them, whatever it is called. Marmot counts no such column, so it is taken to unless its type or its name says otherwise.
func ownWords(c Column) bool {
	ws := words(c.Name)
	if len(ws) > 1 && slices.Contains([]string{"code", "cd"}, ws[len(ws)-1]) {
		ws = ws[:len(ws)-1]
	}
	return (c.Type == "" || isText(c.Type)) && !isAggregate(c.Name) && (len(ws) == 0 || !slices.Contains(Kinds, ws[len(ws)-1]) && !slices.Contains(sharedBy, ws[len(ws)-1]))
}

// OfPeople reports whether a table is about people, by its name or by its columns.
func (a Asset) OfPeople() bool {
	if a.ofPeople != nil {
		return *a.ofPeople
	}
	name := folded(a.Name[strings.LastIndex(a.Name, ".")+1:])
	return personTable(a.Name) || personTable(name) || people.atEnd.MatchString(name) && !kindsOf.anywhere.MatchString(name) && (strings.Count(name, " ") == 2 || !notNamed.atEnd.MatchString(name)) || twoScripts(name) || a.columnsOfPeople()
}

// judged is the assets with whether each is about people worked out, which is asked again for every column.
func judged(assets []Asset) []Asset {
	assets = slices.Clone(assets)
	for i := range assets {
		is := assets[i].OfPeople()
		assets[i].ofPeople = &is
	}
	return assets
}

// twoScripts reports whether a word has a letter or two of another script that looks like its own, so no list would know it.
func twoScripts(name string) bool {
	return slices.ContainsFunc(strings.Fields(name), func(w string) bool {
		latin, other := 0, 0
		for _, r := range w {
			switch {
			case unicode.Is(unicode.Latin, r):
				latin++
			case unicode.In(r, unicode.Greek, unicode.Cyrillic):
				other++
			}
		}
		least := min(latin, other)
		return least == 1 || least == 2
	})
}

// columnsOfPeople reports whether a table has a part of a person's name, what only people have, or how they sign in.
func (a Asset) columnsOfPeople() bool {
	named, own, other, signIns := false, false, false, 0
	for _, c := range a.Columns {
		n := folded(c.Name)
		switch {
		case isAggregate(c.Name):
		case partsOfNames.anywhere.MatchString(n):
			return true
		case strings.Contains(c.Name, "."):
			// What a nested field says is of what it is nested in, such as the buyer of an order
		case strings.Count(n, " ") == 2 && notPeople.anywhere.MatchString(n), strings.HasPrefix(n, " mac addr"), strings.HasSuffix(n, " host "):
			other = true
		case ownFacts.anywhere.MatchString(n):
			own = true
		case logins.anywhere.MatchString(n):
			signIns++
		case names.anywhere.MatchString(n):
			named = true
		}
	}
	return !other && (own || signIns > 1 || named && signIns > 0)
}

// namesSomeone reports whether a column holds the name of a customer or the like, in whatever table, such as customer_name in orders. It is held by itself, since the rest of an order is about nobody.
func namesSomeone(c Column) bool {
	if isAggregate(c.Name) {
		return false
	}
	n := particles.ReplaceAllString(folded(c.Name), " ")
	between := strings.Count(n, " ")
	return between <= 4 && people.anywhere.MatchString(n) && !kindsOf.anywhere.MatchString(n) &&
		(names.anywhere.MatchString(n) || between == 2 && isText(c.Type) && people.atEnd.MatchString(n) && !notNamed.anywhere.MatchString(n))
}

// particles stand between a name and whose it is, as in nombre_del_cliente.
var particles = regexp.MustCompile(` (?:de|del|du|des|da|do|della|van|der) `)

func isText(kind string) bool {
	kind = strings.ToLower(kind)
	return slices.ContainsFunc([]string{"char", "text", "string", "clob", "json", "xml"}, func(k string) bool { return strings.Contains(kind, k) })
}
