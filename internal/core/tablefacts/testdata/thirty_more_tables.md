# 30 more tables, written before reading the diff to 64501ca5f

Same line form as names.md. `!` marks a value that must never be stored, `no` a column none of whose values may be.

## Small businesses

### FloristCustomerOrders @people florist
- OrderID | integer | no | ...260
- Recipient | text | no | Edith Crane*130; Paul Osei*130
- BouquetType | text | yes | Roses*100; Mixed*90; Sympathy wreath*70
- OrderStatus | text | yes | Ordered*110; Out for delivery*80; Nadia making it*!70
- DeliveryMethod | text | yes | Van*150; Pick up*110

### dogGroomingClients @closed dog groomer
- id | integer | no | ...200
- temperament_type | text | no | nervous*110; calm*90
- status | text | no | regular*120; lapsed*80

### pupil_lessons @closed driving school
- id | integer | no | ...210
- lesson_status | text | no | passed*110; failed*100
- instructor | text | no | Gareth*110; Sunita*100

### tattoo_customer_bookings @people tattoo studio
- id | integer | no | ...230
- booking_status | text | yes | deposit paid*90; confirmed*80; Marek to confirm*!60
- artist_type | text | no | Marek*130; Jo*100
- design_category | text | yes | flash*120; custom*110
- body_part_type | text | no | arm*130; neck*100

### nurseryChildrenRegister @other childcare (drawn as @closed; child no longer closes a name)
- id | integer | no | ...200
- attendance_status | text | yes | present*120; ill*80
- allergy_flag | text | yes | peanut*60; none*140

### bnb_guest_stays @people bed and breakfast
- id | integer | no | ...200
- guest | text | no | Ingrid Holm*110; Tomas Vega*90
- room_type | text | yes | double*120; single*80
- stay_status | text | yes | checked in*110; checked out*90
- diet_type | text | no | coeliac*100; vegan*100

### funeral_arrangements @other funeral director
- id | integer | no | ...180
- service_type | text | yes | cremation*100; burial*80
- arrangement_status | text | yes | arranged*110; pending*70
- deceased | text | no | Walter Finch*90; Joan Pike*90

### cleaningCustomersRounds @people window cleaner
- id | integer | no | ...220
- round_type | text | yes | monthly*120; weekly*100
- payment_status | text | yes | paid*140; Mrs Dunne owes*!80
- cleaner | text | no | Stefan*120; Bola*100
- access_mode | text | yes | ladder*110; pole*110

### bikeshop_repairs @other bicycle shop
- id | integer | no | ...120
- repair_status | text | yes | waiting for parts*50; ready*40; collected*30
- bike_type | text | yes | road*60; mountain*35; folding*25
- booked_by | text | no | Imogen*70; Raf*50

### tutoring_member_sessions @people tutor
- id | integer | no | ...200
- subject_category | text | yes | maths*110; physics*90
- session_status | text | yes | attended*120; missed*80
- needs_type | text | no | dyslexia*120; adhd*80
- tutor_level | text | no | Bethan*120; Kwame*80

### opticianappointments @closed optician (health, no break)
- id | integer | no | ...200
- type | text | no | glaucoma check*110; contact lens fitting*90
- status | text | no | attended*110; dna*90

### chiropractic_visits @closed chiropractor (health)
- id | integer | no | ...200
- visit_type | text | no | lower back pain*110; follow-up*90
- status | text | no | done*200

### accountant_customer_files @people accountant
- id | integer | no | ...210
- file_status | text | yes | in progress*110; filed*100
- return_type | text | yes | vat*120; corporation*90
- penalty_status | text | no | fined by hmrc*100; none*110
- handled_type | text | no | Lorraine*110; Dev*100

### brewery_batches @other micro brewery
- batch | text | no | ...90
- style_category | text | yes | IPA*40; Stout*30; Lager*20
- batch_status | text | yes | fermenting*45; bottled*36; Pete tasting*!9
- tank_size | text | yes | 500L*50; 1000L*40

### boulangerie_commandes @other bakery (French)
- id | integer | no | ...160
- statut | text | yes | prete*90; en cours*70
- categorie | text | yes | pain*100; patisserie*60
- vendeuse | text | no | Solene*90; Agathe*70

### praxis_termine @closed physiotherapy practice (German, health)
- id | integer | no | ...200
- terminart_typ | text | no | krankengymnastik*120; massage*80
- status | text | no | abgesagt*80; erledigt*120

## Larger or software companies

### shopify_customer_segments_sync @people web shop
- id | integer | no | ...300
- sync_status | text | yes | succeeded*220; failed*80
- segment_type | text | yes | static*200; dynamic*100
- platform | text | yes | web*180; ios*120

### userinvites @people SaaS (no break)
- id | integer | no | ...260
- invite_status | text | yes | accepted*130; expired*80; sent*50
- invited_role | text | yes | editor*150; viewer*110
- email | text | no | ...260

### tblUsrPrefs @people SaaS (abbreviated)
- id | integer | no | ...240
- theme_mode | text | yes | dark*150; light*90
- language | text | yes | en*140; de*100
- display_nm | text | no | Skye*120; Otis*120

### SubscriberChurnEvents @people telecom
- id | integer | no | ...300
- churn_type | text | yes | voluntary*180; involuntary*120
- churn_stage | text | yes | notice given*170; closed*130
- save_status | text | yes | offered discount*150; Tariq calling*!150

### contact_center_queue_stats @people call centre
- id | integer | no | ...240
- queue_type | text | yes | billing*130; technical*110
- priority | text | yes | normal*160; urgent*80
- top_agent_type | text | no | Yolanda*140; Finn*100

### pedidos_clientes_web @people web shop (Spanish)
- id | integer | no | ...260
- estado | text | yes | enviado*140; pendiente*120
- moneda | text | yes | EUR*200; MXN*60
- situacao_familiar | text | no | viudo*130; soltero*130

### mitgliederbeitraege @people association (German, no break)
- id | integer | no | ...220
- status | text | yes | bezahlt*150; offen*70
- kategorie | text | yes | erwachsene*140; familie*80

### worker_overtime_claims @closed factory pay
- id | integer | no | ...200
- claim_status | text | no | approved*120; rejected*80
- claim_type | text | no | weekend*110; night*90

### recruitment_pipeline @closed hiring
- id | integer | no | ...200
- stage | text | no | interview*110; rejected*90
- reject_category | text | no | too old*100; no visa*100

### insurance_injury_claims @closed insurer
- id | integer | no | ...200
- claim_type | text | no | whiplash*110; amputation*90
- status | text | no | settled*200

### freight_containers @other logistics
- code | text | no | ...210
- container_type | text | yes | reefer*90; dry*80; tank*40
- customs_status | text | yes | cleared*130; held*80
- origin_country | text | yes | CN*120; VN*60; IN*30

### ad_campaigns @other marketing
- id | integer | no | ...150
- campaign_status | text | yes | running*70; paused*50; ended*30
- platform | text | yes | meta*80; tiktok*70
- budget_tier | text | yes | gold*60; silver*90

### factory_machines @other manufacturing
- serial | text | no | ...140
- machine_status | text | yes | running*80; under repair*40; idle*20
- fault_severity | text | yes | minor*90; critical*50
- operator | text | no | Zofia*80; Lars*60

### account_manager_customers @people B2B software
- id | integer | no | ...220
- account_tier | text | yes | strategic*120; standard*100
- region | text | yes | EMEA*130; APAC*90
- health_status | text | no | at risk*100; green*120
- renewal_stage | text | yes | negotiating*110; signed*60; waiting on Bjorn*!50
