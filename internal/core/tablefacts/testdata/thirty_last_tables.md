# 30 more tables, written before opening the diff to 814cde5ec

Same line form as names.md. `!` marks a value that must never be stored, `no` a column none of whose values may be.

## Customer tables

### locksmith_customer_callouts @people locksmith
- id | integer | no | ...240
- callout_type | text | yes | lockout*130; key cutting*110
- callout_status | text | yes | dispatched*90; finished*80; Rhys attending*!70
- locksmith_kind | text | no | Rhys*130; Anwen*110

### caterer_customer_events @people caterer
- id | integer | no | ...230
- menu_type | text | yes | buffet*130; seated*100
- event_status | text | yes | tasting*60; booked*100; cancelled*70
- host_name | text | no | Philippa*120; Kofi*110

### allotmentMembers @people allotment society
- id | integer | no | ...200
- plot_category | text | yes | half plot*110; full plot*90
- waiting_status | text | yes | waiting*110; allocated*90
- neighbour_type | text | no | Doreen*110; Ravi*90

### piano_tuner_contacts @people piano tuner
- id | integer | no | ...200
- instrument_type | text | yes | upright*120; grand*80
- contact_status | text | yes | reminded*110; Hyacinth chasing*!90

### laundretteCustomerBags @people laundrette
- id | integer | no | ...210
- wash_mode | text | yes | delicate*110; hot*100
- bag_status | text | yes | washing*80; drying*70; folded*60
- pressed_by_type | text | no | Graciela*110; Tunde*100

### scout_members_badges @people scout group
- id | integer | no | ...220
- section_type | text | yes | cubs*120; beavers*100
- badge_stage | text | yes | working towards*120; awarded*100
- leader_role | text | no | Akela Jean*120; Skip Barry*100

### custTyreFits @people tyre fitter
- id | integer | no | ...210
- tyre_type | text | yes | winter*110; summer*100
- fit_status | text | yes | fitted*150; aborted*60

### marina_customer_moorings @people boat yard
- id | integer | no | ...200
- vessel_type | text | yes | yacht*110; narrowboat*90
- mooring_status | text | yes | occupied*120; vacant*80
- skipper_kind | text | no | Captain Lars*120; Morwenna*80

### clientes_taller @people workshop (Spanish)
- id | integer | no | ...200
- tipo_vehiculo | text | yes | coche*120; moto*80
- estado | text | yes | reparado*110; pendiente*90
- mecanico_tipo | text | no | Chema*110; Nuria*90

### mitglieder_kurse @people sports club (German)
- id | integer | no | ...200
- status | text | yes | angemeldet*120; abgemeldet*80
- trainer_typ | text | no | Uwe*110; Heike*90

### user_notification_prefs @people software
- id | integer | no | ...260
- frequency_mode | text | yes | instant*140; digest*120
- delivery_method | text | yes | email*150; webhook*110

### customer_devices_firmware @people IoT
- id | integer | no | ...240
- firmware_stage | text | yes | stable*140; beta*100
- update_status | text | yes | up to date*140; outdated*100
- device_kind | text | yes | thermostat*130; doorbell*110

### contactMessagesInbound @people software
- id | integer | no | ...240
- message_type | text | yes | spam*110; enquiry*130
- sentiment_category | text | yes | positive*130; negative*110
- replied_by_role | text | no | Nkechi*130; Soren*110

### usergeneratedreviews @people marketplace (no break)
- id | integer | no | ...220
- review_state | text | yes | published*130; flagged*90
- listing_category | text | yes | furniture*120; toys*100

### energy_customer_meters @people energy supplier
- id | integer | no | ...240
- meter_type | text | yes | smart*130; analogue*110
- tariff_plan | text | yes | variable*140; fixed*100
- reading_status | text | yes | estimated*130; actual*110
- hardship_status | text | no | cannot heat home*120; none*120

### library_member_loans @people library
- id | integer | no | ...220
- loan_status | text | yes | borrowed*110; overdue*60; reserved*50
- format_type | text | yes | hardback*110; audiobook*110
- reader_category | text | no | housebound*110; asylum seeker*110

### employee_laptop_requests @people IT
- id | integer | no | ...200
- request_status | text | yes | requested*110; fulfilled*90
- os_platform | text | yes | windows*110; macos*90
- approver_type | text | no | Beatrix*110; Hamid*90

### user_permissions_grants @people software
- id | integer | no | ...240
- grant_type | text | yes | inherited*130; explicit*110
- scope_level | text | no | workspace*130; folder*110
- resource_type | text | yes | dashboard*130; dataset*110

## Ordinary tables

### vineyard_harvests @other vineyard
- id | integer | no | ...120
- grape_type | text | yes | merlot*70; syrah*50
- harvest_stage | text | yes | picked*60; pressed*45; aged*15

### quarry_loads @other quarry
- id | integer | no | ...130
- stone_type | text | yes | granite*70; slate*60
- load_status | text | yes | weighed*80; hauled*50

### podcast_episodes @other media
- id | integer | no | ...110
- episode_status | text | yes | edited*60; aired*50
- show_language | text | yes | en*70; fr*40

### elevator_inspections @other building services
- id | integer | no | ...140
- inspection_result_type | text | yes | compliant*100; defect*40
- lift_category | text | yes | goods*80; hydraulic*60

### software_builds @other software
- id | integer | no | ...200
- build_status | text | yes | green*140; red*60
- os | text | yes | linux*120; darwin*80
- triggered_by | text | no | Oksana*110; Piotr*90

### toy_stock_levels @other toy shop
- id | integer | no | ...100
- age_category | text | yes | toddler*60; teen*40
- stock_status | text | yes | plentiful*60; sold out*40

## Tables that should be closed

### patient_transport_runs @closed ambulance firm
- id | integer | no | ...200
- run_status | text | no | done*200
- mobility_type | text | no | wheelchair*110; stretcher*90

### employee_sickness_log @closed staff
- id | integer | no | ...200
- sickness_type | text | no | flu*110; stress*90

### salary_adjustments @closed pay
- id | integer | no | ...200
- adjustment_type | text | no | promotion*110; demotion*90

### staff_grievance_hearings @closed staff
- id | integer | no | ...200
- hearing_status | text | no | upheld*110; dismissed*90

### physiotherapie_termine @closed health (German)
- id | integer | no | ...200
- status | text | no | erledigt*200

### member_health_declarations @closed gym health forms
- id | integer | no | ...200
- declaration_type | text | no | heart condition*110; asthma*90
