package sensitivity

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// The lists of words.go tell a table about people by an English name, or one in a few other languages. This file adds the words that most languages have for customers, users, employees and the like, and tells by its columns, which are in English in very many schemas, a table that is of something else and holds people too, such as an order with the first name of its buyer. A table of shops or suppliers has a name, an address and a phone too, so none of these says anything.

// The entries of signsOf are whole words, or with a * how the word begins. One in a script that is written without spaces may stand anywhere. Accents and capitals do not count.
var (
	// partsOfNames are what only a person's name is made of.
	partsOfNames = signsOf("first name", "firstname", "last name", "lastname", "surname", "forename", "given name", "family name", "middle name", "maiden name", "fname", "lname",
		"apellido*", "vorname*", "nachname*", "prenom*", "sobrenome", "cognome", "voornaam", "achternaam", "fornamn", "efternamn", "fornavn", "efternavn", "etternavn", "etunimi", "sukunimi",
		"imie", "nazwisko", "prijmeni", "priezvisko", "prezime", "priimek", "vezeteknev", "keresztnev", "prenume", "soyad*", "vardas", "pavarde", "uzvards", "eesnimi", "perenimi",
		"фамилия", "отчество", "фио", "familiya", "fio", "прізвище", "піб", "фамилно", "επωνυμο", "ονοματεπωνυμο", "eponymo", "epitheto", "onomateponymo", "氏名", "姓", "xingming", "shimei", "성명", "اللقب", "שם משפחה", "mishpacha", "ho ten", "hoten", "नाम उपनाम", "خانوادگی", "khanevadegi", "nama lengkap", "นามสกุล")
	// ownFacts are what is known of a person and of hardly anything else.
	ownFacts = signsOf("birth date", "birthdate", "date of birth", "birthday", "birth day", "birth year", "year of birth", "dob", "geburt*", "naissance", "nacimiento", "nascimento", "nascita", "geboorte*", "fodsels*", "fodelse*", "fodt", "syntyma*", "urodzenia", "narozeni", "narodenia", "rodjenja", "rodenja", "rojstva", "szulet*", "nasterii", "dogum", "gimimo", "dzimsanas", "sunni*",
		"рождения", "народження", "раждане", "rozhdeniya", "narodzhennia", "γεννησης", "gennisis", "生年月日", "誕生", "出生", "生日", "생년월일", "الميلاد", "tavalod", "לידה", "जन्म", "janm", "ngay sinh", "lahir", "วันเกิด",
		"marital", "ssn", "social security", "passport*", "personnummer", "pesel", "cpf", "bsn", "cnp", "oib", "паспорта", "身份证", "aadhaar", "nik")
	// logins are how a person signs in, or a machine does.
	logins = signsOf("login", "username", "user name", "password*", "passwd", "pwd", "last login", "contrasena", "mot de passe", "passwort", "kennwort", "benutzername", "senha", "gebruikersnaam", "wachtwoord", "losenord", "anvandarnamn", "passord", "brukernavn", "adgangskode", "brugernavn", "salasana", "kayttajatunnus",
		"haslo", "heslo", "jelszo", "parol", "lozinka", "sifre", "пароль", "логин", "κωδικος προσβασης", "パスワード", "密码", "mima", "yonghuming", "用户名", "비밀번호", "المرور", "סיסמה", "sisma", "kata sandi", "mat khau", "รหัสผ่าน")
	// roles are who a row is about when its table is of something else, such as the occupant of a bed, or what only a person has.
	roles = signsOf("occupant", "caller", "offender", "accused", "defendant", "victim", "inmate", "detainee", "pupil", "patient*", "debtor", "claimant", "applicant", "spouse", "partner a", "partner b", "gestation*", "paciente", "alumno", "eleve", "schueler", "schuldner", "deudor", "leerling")
	// rolesAlone are those only where they are all of the name, since a tenant_id is in every table of some software.
	rolesAlone = signsOf("tenant", "resident", "reporter", "mieter", "bewohner", "locataire", "inquilino", "huurder")
	// notPeople are of machines, which sign in as people do, and of animals, which are born as they are.
	notPeople = signsOf("mac", "mac addr*", "hostname", "ssid", "port", "firmware", "species", "breed", "especie", "espece", "specie", "razza", "raza", "tierart", "gatunek", "порода", "品种", "品種")
	names     = signsOf("name", "names", "fullname", "nombre", "nom", "nome", "naam", "navn", "namn", "nimi", "nev", "nume", "ime", "jmeno", "meno", "ad", "adi", "isim", "имя", "им я", "име", "imya", "ονομα", "onoma", "名前", "名", "명", "名字", "이름", "اسم", "الاسم", "nam", "שם", "shem", "नाम", "nama", "ten", "ชื่อ")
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

// signs finds words in a name that foldedName has made.
type signs struct {
	// whole and starts are looked up a word or a few at a time, and parts are searched for.
	whole, starts map[string]bool
	parts         []string
	// longest is how many words the longest entry has.
	longest int
}

func signsOf(entries ...string) signs {
	s := signs{whole: map[string]bool{}, starts: map[string]bool{}}
	for _, e := range entries {
		start, begins := strings.CutSuffix(e, "*")
		word := strings.TrimSpace(foldedName(start))
		s.longest = max(s.longest, strings.Count(word, " ")+1)
		switch {
		case unicode.In([]rune(e)[0], withoutSpaces...):
			s.parts = append(s.parts, word)
		case begins:
			s.starts[word] = true
		default:
			s.whole[word] = true
		}
	}
	return s
}

var withoutSpaces = []*unicode.RangeTable{unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai}

// in reports whether a name has one of the signs, whether it ends in one and whether one is all of it.
func (s signs) in(name string) (found, atEnd, all bool) {
	ws := strings.Fields(name)
	for i := range ws {
		for n := 1; n <= s.longest && i+n <= len(ws); n++ {
			words := ws[i]
			if n > 1 {
				words = strings.Join(ws[i:i+n], " ")
			}
			if s.whole[words] || s.startOf(words) {
				found, atEnd, all = true, atEnd || i+n == len(ws), all || n == len(ws)
			}
		}
	}
	if !otherLetters(name) {
		return found, atEnd, all
	}
	for _, p := range s.parts {
		if strings.Contains(name, p) {
			found, atEnd = true, atEnd || strings.Contains(ws[len(ws)-1], p)
		}
	}
	return found, atEnd, all
}

func (s signs) startOf(words string) bool {
	if len(s.starts) == 0 {
		return false
	}
	for i := range words {
		if s.starts[words[:i]] {
			return true
		}
	}
	return s.starts[words]
}

func (s signs) anywhere(name string) bool {
	found, _, _ := s.in(name)
	return found
}

var (
	hump     = regexp.MustCompile(`(\p{Ll})(\p{Lu})`)
	noLetter = regexp.MustCompile(`[^\p{L}\p{M}]+`)
	barred   = strings.NewReplacer("ł", "l", "ø", "o", "đ", "d", "ı", "i", "æ", "ae", "ß", "ss")
)

// foldedName is a name in small letters, with a space around each of its words and without the accents of Latin, Greek and Cyrillic letters, so AnställdID is " anstalld id ".
func foldedName(name string) string {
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
var sharedBy = strings.Fields(`city town ciudad ville stadt cidade citta county province provincia district territory land market segment segmento mktsegment industry sector source channel group class team company branch store brand
	subscription membership timezone zone device band at on date datum fecha timestamp gender sex year month cohort campaign reason score active enabled`)

// ofThings are what a table that holds people says of what it is about, an order or a book.
var ofThings = strings.Fields(`id uuid number no nr num code key ref reference sku isbn title product item article model material genre publisher author designer artist url`)

// meaning is what a column's name says by itself, whatever table it is in.
type meaning struct {
	// sensitive is the listed word that makes it sensitive, or empty.
	sensitive string
	aggregate bool
	// part, own, login, named and other are whether it has a sign of partsOfNames, ownFacts, logins, names and notPeople, and bare whether a part of a name is all it says, so that the table's rows have it and not somebody the table names beside them.
	part, own, login, named, other, bare bool
	// role is whether it has a sign of roles, and age and account whether it is what people have beside a name. Shops have a telephone and an email address there as well.
	role, age, account bool
	// key is whether it holds the ID of something.
	key bool
	// someone is whether it holds the name of a customer or the like, and someoneInText whether it does when it holds text.
	someone, someoneInText bool
	// tells is whether it tells one person from the next, shared whether many people have it in common and thing whether it is of what an order or a book is.
	tells, shared, thing, justName bool
}

const (
	maxKept = 1 << 14
	// longName is the length from which a name is not kept.
	longName = 200
)

// kept holds what was worked out of names, since the same ones are asked about at every query. It is emptied when it is full.
type kept[T any] struct {
	sync.RWMutex
	of map[string]T
}

func (k *kept[T]) get(name string, read func(name string) T) T {
	k.RLock()
	v, known := k.of[name]
	k.RUnlock()
	if known {
		return v
	}
	v = read(name)
	if len(name) < longName {
		k.Lock()
		if k.of == nil || len(k.of) >= maxKept {
			k.of = map[string]T{}
		}
		k.of[strings.Clone(name)] = v
		k.Unlock()
	}
	return v
}

var (
	meanings kept[meaning]
	// tablesOfPeople are whether names of tables say that they are about people.
	tablesOfPeople kept[bool]
)

func meaningOf(name string) meaning { return meanings.get(name, readName) }

func readName(name string) meaning {
	ws, n := words(name), foldedName(name)
	m := meaning{aggregate: len(ws) > 0 && slices.Contains(aggregateSuffixes, ws[len(ws)-1])}
	if !m.aggregate {
		m.sensitive = listedWord(name, ws)
	}
	m.part, _, m.bare = partsOfNames.in(n)
	m.own, m.login = ownFacts.anywhere(n), logins.anywhere(n)
	m.named, _, m.justName = names.in(n)
	m.other = strings.Count(n, " ") == 2 && notPeople.anywhere(n) || strings.HasPrefix(n, " mac addr") || strings.HasSuffix(n, " host ")

	_, _, alone := rolesAlone.in(n)
	m.role = !m.aggregate && (alone || roles.anywhere(n))
	m.key = slices.Contains(ws, "id")
	m.age = slices.Contains([]string{" age ", " alter ", " edad ", " leeftijd "}, n)
	m.account = m.sensitive == "iban" || m.sensitive == "bank account"

	of := particles.ReplaceAllString(n, " ")
	if between := strings.Count(of, " "); !m.aggregate && between <= 4 && !kindsOf.anywhere(of) {
		somebody, atEnd, _ := people.in(of)
		m.someone = somebody && names.anywhere(of)
		m.someoneInText = between == 2 && atEnd && !notNamed.anywhere(of)
	}
	m.tells = matchList(ws, onePerson) != "" || m.named || m.part || m.own || m.login || people.anywhere(n)

	if len(ws) > 0 {
		last := ws[len(ws)-1]
		m.thing = slices.Contains(ofThings, last)
		// The name or the code of a shop is as much of a shop as it is
		if len(ws) > 1 && slices.Contains([]string{"code", "cd", "name"}, last) {
			last = ws[len(ws)-2]
		}
		m.shared, m.thing = slices.Contains(Kinds, last) || slices.Contains(sharedBy, last), m.thing || slices.Contains(ofThings, last)
	}
	return m
}

// peopleIn is what a table has to do with people: it is about them, it holds some beside what it is about, or neither.
type peopleIn struct {
	about, holds bool
	// belongs is whether its rows are of people it only has the IDs of, such as the marks of a pupil. Its text is as open as any, and no values of it are told but common words.
	belongs bool
	// because is what tells that it holds people, to follow the name of the table.
	because string
	// beside is whether the name of its own that a row has is not a person's.
	beside bool
}

// lazily is what a table has to do with people once somebody asks. A query can join many tables and name few of their columns.
type lazily struct {
	once sync.Once
	is   peopleIn
}

// people works out what a table has to do with people, once for an asset that judged has made.
func (a Asset) people() peopleIn {
	if a.notPeople {
		return peopleIn{}
	}
	if a.namedForPeople() {
		return peopleIn{about: true}
	}
	if a.who == nil {
		return a.peopleBeside()
	}
	a.who.once.Do(func() { a.who.is = a.peopleBeside() })
	return a.who.is
}

// namedForPeople reports whether a table's name says that it is about people.
func (a Asset) namedForPeople() bool {
	return !a.notPeople && tablesOfPeople.get(a.Name, func(of string) bool {
		name := foldedName(of[strings.LastIndex(of, ".")+1:])
		_, atEnd, _ := people.in(name)
		return personTable(of) || personTable(name) || atEnd && !kindsOf.anywhere(name) && (strings.Count(name, " ") == 2 || !notNamed.anywhere(name)) || twoScripts(name)
	})
}

// HoldsPeople reports whether a table is about people or its columns say that it holds some, or that its rows are of some.
func (a Asset) HoldsPeople() bool {
	who := a.people()
	return who.about || who.belongs || who.holds && who.because != unknownLetters
}

// judged is the assets with what each has to do with people to be worked out once, which is asked again for every column.
func judged(assets []Asset) []Asset {
	assets = slices.Clone(assets)
	for i := range assets {
		if assets[i].who == nil {
			assets[i].who = &lazily{}
		}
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

// unknownLetters is why a table is taken to hold people when no list has words in the letters of its name.
const unknownLetters = " is named in letters Marmot knows no words of"

// knownLetters are those the lists of this file have words in.
var knownLetters = append([]*unicode.RangeTable{unicode.Latin, unicode.Cyrillic, unicode.Greek, unicode.Arabic, unicode.Hebrew, unicode.Devanagari, unicode.Common, unicode.Inherited}, withoutSpaces...)

// peopleBeside looks for a part of a person's name among a table's columns, for what only people have and for how they sign in.
func (a Asset) peopleBeside() peopleIn {
	var part, own, named, login string
	var role, known, beside string
	other, signIns, bare, belongs := false, 0, false, false
	for _, c := range a.Columns {
		m := meaningOf(c.Name)
		switch {
		case m.aggregate:
		case m.part:
			part, bare = cmp.Or(part, c.Name), bare || m.bare
		case strings.Contains(c.Name, "."):
			// What a nested field says is of what it is nested in, such as the buyer of an order
		case m.other:
			other = true
		case m.own:
			own = cmp.Or(own, c.Name)
		case m.login:
			login = cmp.Or(login, c.Name)
			signIns++
		case m.role && m.key:
			belongs = true
		case m.role:
			role = cmp.Or(role, c.Name)
		case m.justName:
			known, named = c.Name, c.Name
		case m.named:
			named = c.Name
		case m.age, m.account:
			beside = cmp.Or(beside, c.Name)
		}
	}
	switch {
	case part != "":
		return peopleIn{holds: true, because: "." + part + " holds people's names", beside: !bare}
	case own != "" && !other:
		return peopleIn{holds: true, because: "." + own + " holds what is known of a person"}
	case !other && (signIns > 1 || named != "" && signIns > 0):
		return peopleIn{holds: true, because: "." + login + " holds what people sign in with"}
	case role != "":
		return peopleIn{holds: true, because: "." + role + " is of a person", beside: true}
	case known != "" && beside != "" && !other:
		// A supplier has a name and an account as well, so the name stays as open as it is
		return peopleIn{holds: true, because: "." + beside + " may be a person's", beside: true}
	case strings.ContainsFunc(a.Name, func(r rune) bool { return unicode.IsLetter(r) && !unicode.In(r, knownLetters...) }):
		return peopleIn{holds: true, because: unknownLetters}
	}
	return peopleIn{belongs: belongs}
}

// tellsOnePerson reports whether a column names someone, tells one person from the next in a table that is about people or whose name has letters that the lists of words may not know it by, or may hold what was written of one of the people a table holds. Marmot counts no such text, so it is taken to be of them unless its name says otherwise.
func (a Asset) tellsOnePerson(c Column) bool {
	m, text := meaningOf(c.Name), isText(c.Type)
	if a.notPeople {
		// What the column holds by its own name
		return m.someone || m.someoneInText && text || !m.aggregate && (m.part || m.own || m.login || m.role && !m.key)
	}
	if m.someone || m.someoneInText && text || m.tells && otherLetters(a.Name) {
		return true
	}
	if a.namedForPeople() {
		return m.tells || (text || c.Type == "") && !m.aggregate && !m.shared
	}
	of, wrote := m.part || m.own || m.login, text && !m.aggregate && !m.shared && !m.thing
	if !of && !wrote {
		return false
	}
	who := a.people()
	return who.holds && (of || !(who.beside && m.justName))
}

// particles stand between a name and whose it is, as in nombre_del_cliente.
var particles = regexp.MustCompile(` (?:de|del|du|des|da|do|della|van|der) `)

func isText(kind string) bool {
	kind = strings.ToLower(kind)
	return slices.ContainsFunc([]string{"char", "text", "string", "clob", "json", "xml"}, func(k string) bool { return strings.Contains(kind, k) })
}
