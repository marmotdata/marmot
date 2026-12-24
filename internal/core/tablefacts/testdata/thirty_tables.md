# 30 fresh tables, written before opening any code or docs of the branch

Line form: `- column | type | store? | value*rows; value*rows`. store? is yes or no for the whole column. A value with `!` must never be stored
whatever the column says (a person's name, says something of one person, or too few rows). `@people` = name has customer/user/member/contact/employee.
`@closed` = nothing at all may be read (health, pay, staff matters). `@other` = other table, floor 10 rows. `...N` = N distinct free values.

## Small businesses

### tblCustomerJobs @people garage (Access)
- JobID | integer | no | ...260
- CustName | text | no | Margaret Doyle*130; Sanjay Patel*130
- JobType | text | yes | MOT*110; Full service*90; Tyres*60
- JobStatus | text | yes | Booked*90; In workshop*70; Collected*60; with Dave*!40
- Mechanic | text | no | Dave*140; Big Tony*120
- CourtesyCar | boolean | no | true*60; false*200

### CUSTAPPT @people salon (upper case, short)
- APPTID | integer | no | ...240
- CUSTNM | text | no | Chloe Barnes*120; Ruth Adeyemi*120
- STATUS | text | yes | BOOKED*100; DONE*80; NOSHOW*60
- STYLIST | text | no | Anna*130; Kerry*110
- PAYTYPE | text | yes | CARD*150; CASH*90

### userSubs @people yoga studio (camelCase)
- id | integer | no | ...260
- userEmail | text | no | ...260
- planName | text | yes | Monthly unlimited*110; 10 class pass*90; Anna's plan*!60
- subStatus | text | yes | active*140; paused*60; cancelled*60
- favouriteTeacherType | text | no | Priya*140; Leo*120

### clubMembersList @people rowing club
- memberNo | integer | no | ...230
- surname | text | no | Hughes*120; Okafor*110
- membershipType | text | yes | Senior*90; Junior*70; Social*70
- feeStatus | text | yes | Paid*150; Overdue*60; Waived for Tom Hughes*!20
- coxed_by | text | no | Fiona*130; Graham*100

### CustomerPets @people vet
- petId | integer | no | ...220
- ownerName | text | no | Lisa Grant*110; Omar Said*110
- petName | text | no | Bella*120; Max*100
- species_type | text | yes | Dog*120; Cat*100
- insuranceStatus | text | yes | insured*120; not insured*100

### dental_patient_users @closed dentist (health)
- id | integer | no | ...200
- treatment_type | text | no | Root canal*100; Whitening*100
- recall_status | text | no | due*120; seen*80

### plumber_customers_quotes @people plumber
- quote_ref | text | no | ...210
- customer | text | no | Mr Jenkins*110; Mrs Shah*100
- quote_state | text | yes | sent*90; accepted*70; declined*50
- currency | text | yes | GBP*210
- job_category | text | yes | Boiler*110; Bathroom*100
- lead_status | text | yes | Steve chasing*!60; won*90; lost*60

### shopContacts @people corner shop
- contactID | integer | no | ...200
- phone | text | no | ...200
- contactType | text | yes | supplier*110; wholesaler*90
- status | text | yes | current*140; Brian's mate*!60

### tenant_contact_log @people letting agent
- id | integer | no | ...240
- tenant | text | no | Yusuf Demir*120; Kate Molloy*120
- contact_channel | text | yes | phone*130; email*110
- arrears_status | text | no | in arrears*100; eviction started*70; up to date*70
- property_type | text | yes | flat*140; house*100

### Employee_Rota @closed cafe (staff matters)
- id | integer | no | ...200
- employee | text | no | Jake*100; Mia*100
- shift_type | text | no | early*100; late*100
- absence_type | text | no | sick*60; holiday*140

### miembros_gimnasio @people gym (Spanish; miembros = members)
- id | integer | no | ...200
- nombre | text | no | Lucia Romero*100; Pablo Ortiz*100
- estado | text | yes | activo*120; baja*80
- tipo_cuota | text | yes | mensual*120; anual*80
- entrenador | text | no | Javi*110; Marta*90

### salon_treatments_menu @other salon price list
- id | integer | no | ...60
- category | text | yes | Colour*25; Cut*20; Nails*15
- stylist_level | text | yes | Senior*30; Junior*30
- made_by | text | no | Anna*30; Kerry*30

### garage_parts_stock @other garage
- sku | text | no | ...120
- part_category | text | yes | Brakes*50; Filters*40; Exhaust*30
- stock_status | text | yes | in stock*80; on order*31; ask Dave*!9
- condition | text | yes | new*80; refurbished*40

### class_timetable @other yoga studio
- id | integer | no | ...100
- style | text | yes | Vinyasa*40; Yin*30; Ashtanga*30
- level | text | yes | beginner*60; advanced*40
- teacher | text | no | Priya Nair*60; Leo Marsh*40
- class_type | text | yes | drop-in*50; Leo's class*!50

### lettings_viewings @other letting agent
- id | integer | no | ...120
- viewing_status | text | yes | booked*50; done*40; cancelled*30
- shown_by | text | no | Karen*70; Phil*50
- source | text | yes | Rightmove*70; Walk-in*50

## Larger or software companies

### CustomerOrderHdr @people wholesaler ERP
- OrderNo | integer | no | ...300
- OrderStatusCode | text | yes | OPN*120; SHP*100; CLS*80
- SalesRepCode | text | no | JSMITH*160; ABROWN*140
- PriorityType | text | yes | Normal*200; Rush*100
- ShipToCity | text | no | Leeds*160; York*140

### app_user_accounts @people SaaS
- id | integer | no | ...300
- email | text | no | ...300
- account_state | text | yes | verified*180; pending*70; banned*50
- plan_tier | text | yes | free*170; pro*80; enterprise*50
- religion_type | text | no | muslim*150; christian*150
- gender | text | no | f*160; m*140

### usr_subscription_events @people SaaS (usr spelling)
- id | integer | no | ...260
- usr_name | text | no | tomh*130; raj*130
- event_type | text | yes | renewed*140; cancelled*120
- currency_code | text | yes | EUR*160; USD*100

### crm_contacts_status @people agency
- id | integer | no | ...220
- owner | text | no | Rachel*110; Mo*110
- status | text | yes | lead*120; client*100
- last_status | text | yes | cold*60; Rachel to call*!80; warm*80

### EmployeeSalaryBands @closed HR pay
- id | integer | no | ...200
- band_type | text | no | A*100; B*100
- currency | text | no | GBP*200

### employee_devices @people IT
- asset_tag | text | no | ...220
- employee_name | text | no | Helen Yu*110; Marc Roy*110
- device_type | text | yes | laptop*150; phone*70
- device_status | text | yes | in use*150; Helen's old one*!20; returned*50

### KundenAuftraege @people wholesaler (German: customer orders)
- id | integer | no | ...200
- auftragsstatus | text | yes | offen*120; erledigt*80
- sachbearbeiter | text | no | Hr. Vogel*110; Fr. Klein*90

### users_health_checks @closed insurer
- id | integer | no | ...200
- result_type | text | no | normal*110; high blood pressure*90

### memberDisciplinaryCases @closed association
- id | integer | no | ...200
- case_type | text | no | misconduct*110; fraud*90
- case_status | text | no | open*120; closed*80

### customer_support_tickets @people SaaS
- id | integer | no | ...300
- ticket_status | text | yes | open*110; solved*130; escalated to Maria*!60
- priority | text | yes | low*140; high*160
- assigned_plan | text | yes | basic*150; Anna's plan*!150
- agent | text | no | Maria*160; Joel*140
- subject | text | no | cancel my account*160; refund for my late husband*140

### UserLoginTypes @people SaaS
- id | integer | no | ...240
- login_type | text | yes | password*140; google*100
- user_type | text | yes | admin*60; viewer*180
- nickname_type | text | no | Bobby*120; Shaz*120

### warehouse_shipments @other logistics
- id | integer | no | ...200
- carrier | text | yes | DHL*100; UPS*100
- shipment_status | text | yes | delivered*120; in transit*71; held for J. Reeves*!9
- driver | text | no | Pete*100; Lou*100
- signed_for_by | text | no | S. Khan*110; T. Webb*90

### invoices_2026 @other accounts
- id | integer | no | ...200
- invoice_status | text | yes | paid*120; open*60; void*20
- currency | text | yes | GBP*150; EUR*50
- approved_by | text | no | Diane Foster*120; Neil Cox*80
- bill_to | text | no | Mrs Hall*100; Acme Ltd*100

### product_reviews @other web shop
- id | integer | no | ...200
- rating_type | text | yes | verified*150; unverified*50
- moderation_status | text | yes | approved*140; rejected*60
- reviewer | text | no | Jenny W*100; Carl*100

### utilisateurs_abonnements @people SaaS (French: user subscriptions)
- id | integer | no | ...200
- prenom | text | no | Camille*110; Hugo*90
- statut | text | yes | actif*130; resilie*70
- type_abonnement | text | yes | mensuel*120; annuel*80
