# X1-naive

| Strategy | Buyers | Units | Most units oversold at once | Audits with violations | Reserves/s in the first 30 s | Time until no unit was free | Reserves/s until then | Successful reserve p50 / p99 | Busy answers | No answer |
|---|---|---|---|---|---|---|---|---|---|---|
| naive | 15000 | 10000 | 946 | 383 of 412 | 112 | never | - | 2021 / 2689 ms | 91.4 % | 0.0 % |

The run is valid and gave the expected result.

- Final audit: I2, unit held by several live orders, 831 times: unit 1 is held by 2 live orders: 01a2d12c-5ba3-7be4-a805-5b44ff8b8ace, 01a2d12e-3da1-768a-9bfe-427e6ec6eb37
- Final audit: I2, live order and its unit disagree, 4203 times: order 01a2d12c-5ba3-7be4-a805-5b44ff8b8ace is paid for unit 1, but the unit is sold for order 01a2d12e-3da1-768a-9bfe-427e6ec6eb37
- Final audit: I2, taken unit without a live order, 68 times: unit 22 is sold for order none, which is missing
Final audit of I1, I2, I3, I4, I5, I6, I7: 5102 violations, 4324 orders paid, 0 charged twice.

| Recovery path | Times needed |
|---|---|
| Hold ran out | 2137 |
| Order cancelled by the buyer | 208 |
| Repeated request answered from its key | 42 |
| Buyer told that they already have an order | 15 |
| Request turned away as busy | 110094 |
| Duplicate webhook ignored | 0 |
| Lost webhook made up for by asking | 0 |
| Payment created, but its answer lost | 0 |
| Payment that was never created | 296 |
| Payment cancelled at the deadline | 0 |
| Unit released while the provider was silent | 0 |
| Late payment refunded | 0 |
| Duplicate mail ignored | 0 |
| Message sent again | 0 |
| Database transaction run again | 13 |

Units sold more than once, from the worst audit:

- unit 1 is held by 3 live orders: 01a2d12c-5b8d-7d99-bc74-a4f41b949e81, 01a2d12c-5ba3-7be4-a805-5b44ff8b8ace, 01a2d12c-5bac-73d3-b5b0-6dc9fa765912
- unit 2 is held by 9 live orders: 01a2d12c-5bee-7d48-a0c0-21e9756597bf, 01a2d12c-5c38-79b4-8e7a-eac5259e6f57, 01a2d12c-5c3f-77eb-ac4d-da8d95f72874, 01a2d12c-5c41-72fb-bc01-b8f772a5ba98, 01a2d12c-5c59-7587-8fc1-a38bf7786477, 01a2d12c-5c5b-7978-8dcb-d9ca17896b7c, 01a2d12c-5c5c-71e0-818f-dc230a40bc84, 01a2d12c-5c98-7b2d-8628-b6a3f8d0ec0a, 01a2d12c-5ca8-7cb3-a555-2cea50c38231
- unit 3 is held by 6 live orders: 01a2d12c-5cfe-7baf-908b-8cdd7756618e, 01a2d12c-5d07-7ec8-8a5e-b02f026712a3, 01a2d12c-5d08-79d6-9d10-5e98a26d6939, 01a2d12c-5d1a-7105-9351-f8e2d0555839, 01a2d12c-5d1a-7325-8e71-f8b0675b191a, 01a2d12c-5d1b-7b4e-8e47-b02fba62019f
- unit 4 is held by 11 live orders: 01a2d12c-5d1e-79b3-a516-43aaf7f598fb, 01a2d12c-5d23-71ce-8641-de558fa75e34, 01a2d12c-5d5d-773c-8f24-feb6b598bf6d, 01a2d12c-5d5f-7e1f-866e-09a6b0809376, 01a2d12c-5d63-7e2d-8c44-6c19cded0520, 01a2d12c-5d66-71fa-b0ac-4fe443bf8189, 01a2d12c-5d6b-7e76-b06a-de854ba180a7, 01a2d12c-5d70-7c8d-871c-c90f06d0f814, 01a2d12c-5d71-73c5-9703-09cc8876bf63, 01a2d12c-5d7a-7599-b201-883287f6f3ba, 01a2d12c-5d82-789a-9f35-00d937eb1115
- unit 5 is held by 4 live orders: 01a2d12c-5dc4-7741-b2e5-38467be2824b, 01a2d12c-5dd7-7645-9065-b280c7e2ce78, 01a2d12c-5df7-7559-b158-8387a5e39965, 01a2d12c-5e14-7763-ae89-51209636ba6e
- unit 6 is held by 4 live orders: 01a2d12c-5e28-77e3-ba24-64febd8eafe0, 01a2d12c-5e30-7722-99f1-d9b8065e2387, 01a2d12c-5e3f-7836-9472-1052ec98ded1, 01a2d12c-5e84-7e6a-8de3-fc67ba095d15
- unit 7 is held by 23 live orders: 01a2d12c-5e9b-79a5-99df-ed3a01450dc9, 01a2d12c-5ea2-7920-87df-826104d8e8cd, 01a2d12c-5ea4-7dab-8037-feedc81fed46, 01a2d12c-5eb3-7d49-9f20-d7fc18fec854, 01a2d12c-5ec4-7949-952e-318302d32fa6, 01a2d12c-5ed7-72a5-b525-42206c04360d, 01a2d12c-5ee0-7d10-a0c1-e43d90d0a4e8, 01a2d12c-5ef9-7a3d-9129-4e9b583ceea7, 01a2d12c-5f02-7a51-b90f-d763ec784004, 01a2d12d-3cd1-7c87-9ffb-30b54cb3360d, 01a2d12d-3cf2-7d8f-b42b-2ce23ec66129, 01a2d12d-3cf7-7aba-a12e-fbfdc673e48c, 01a2d12d-3cff-7e47-b6c7-12ad2098fd4b, 01a2d12d-3d12-7e8c-8b02-babeae71b266, 01a2d12d-434c-717f-a192-229ff3858686, 01a2d12d-4370-7d8e-b581-3bbb25d8eb74, 01a2d12d-4388-7ac5-85c9-677889b7e6c3, 01a2d12d-4394-73d6-acbd-80a3eb14d5fd, 01a2d12d-43ae-7790-8ae9-45904786262e, 01a2d12d-43af-7f10-8d85-2bc0515d3279, 01a2d12d-43b8-7581-9591-e9cb400f5b16, 01a2d12d-43cb-76be-a312-05b6e5d8733a, 01a2d12d-43cc-73ee-a4e8-274b6dd24423
- unit 8 is held by 4 live orders: 01a2d12c-5f14-7542-8328-a2288f08fc12, 01a2d12c-5f21-7e76-9f98-4f6dd5584ea2, 01a2d12c-5f26-731b-b207-b075949f47c3, 01a2d12c-5f26-76d1-8fc8-82e2922683a8
- unit 9 is held by 6 live orders: 01a2d12c-5f36-7a5f-9a59-43f25383644d, 01a2d12c-5f3e-77fd-932f-7edde63055f2, 01a2d12c-5f45-7620-b072-93ca81f79d3f, 01a2d12c-5f4f-7c60-9ce8-78cbb98d7b6c, 01a2d12c-5f59-77c6-a2c7-3b19bc0c3d01, 01a2d12c-5f62-7456-a749-09240bddf49d
- unit 10 is held by 5 live orders: 01a2d12c-5f6a-726c-a8c2-d81d938c60d0, 01a2d12c-5f73-7e5a-998a-cc2d4bc813ec, 01a2d12c-5f7b-7061-88d6-8de07ffc38fe, 01a2d12c-5f85-75a3-b96d-b4bcb31f1e88, 01a2d12c-5f8a-7aa5-b6ac-5ee01b06e5ef
- unit 11 is held by 3 live orders: 01a2d12c-5f90-7214-8195-305794d05cc0, 01a2d12c-5f9a-7319-b6ea-876e3173abf1, 01a2d12c-5f9f-7488-86f7-f0f23fc2ed8a
- unit 12 is held by 19 live orders: 01a2d12c-5fa4-78b0-85ff-1b370ecb609a, 01a2d12c-5faa-79e9-aa9b-5df9d6acbfc8, 01a2d12c-5fb1-7a24-a909-58d93bd29d77, 01a2d12c-5fb9-7ac8-8899-0ed57d884298, 01a2d12c-5fbf-7e3d-ba6b-012706e66ba6, 01a2d12c-5fc8-7a74-b0a6-8a337d820b23, 01a2d12c-5fce-7525-9137-b2c113926b52, 01a2d12c-5fdb-78c2-a819-eea082a3028c, 01a2d12c-5fdf-7a63-87f4-3438327bc343, 01a2d12c-5fe7-7655-b617-3e9e885bdf8f, 01a2d12c-5ff0-7b2e-b882-2ba8daeeb319, 01a2d12c-5ffa-72ec-b7b8-874263f06143, 01a2d12c-5fff-726c-aff2-542e63b485d1, 01a2d12c-6010-798f-90f8-c10fc63d4986, 01a2d12c-6018-7407-8b1d-e0f9c2ba8085, 01a2d12c-601f-71ec-8b8a-7d6c1392febf, 01a2d12c-6026-70ad-8b03-193a0bc45647, 01a2d12c-6030-72a2-9cab-1bf11c42946a, 01a2d12d-6b29-7444-b8d6-8126c38b3bd7
- unit 13 is held by 5 live orders: 01a2d12c-6037-78a0-989a-19fed7bdbb57, 01a2d12c-603e-741d-b2f5-e4013ad67fc5, 01a2d12c-604a-71f1-a6d5-2ccf33fb2565, 01a2d12c-ff4f-72fb-bb89-9d7b88271df1, 01a2d12c-ff59-79d6-88ba-a07ea2c5f13a
- unit 14 is held by 4 live orders: 01a2d12c-6058-79b7-97a8-702d43d3a9c0, 01a2d12c-6060-7932-b872-2aff8f193140, 01a2d12c-6068-7ce3-92ac-4d06d8dcc3b2, 01a2d12c-606f-74fa-8074-e073fa20d430
- unit 15 is held by 3 live orders: 01a2d12c-6077-744c-a095-10ed1805c665, 01a2d12c-607c-7cb2-8435-1d92ec2f2895, 01a2d12c-6083-7b07-ad14-35e7aefdc86d
- unit 16 is held by 5 live orders: 01a2d12c-608a-7d75-9ab8-f67a74d2f1a2, 01a2d12c-6091-7f08-991e-5e8924a9443d, 01a2d12c-609e-7c65-af73-63fa8c7a24ba, 01a2d12c-60a5-766f-a1dc-99cdd3c7e666, 01a2d12c-60ab-7d94-b14e-9348768ae923
- unit 17 is held by 6 live orders: 01a2d12c-60b5-7632-b0f9-6df45ce02205, 01a2d12c-60b8-74e2-a68c-a739ce6018e3, 01a2d12c-60bf-79b4-9ad6-22cefd0258a1, 01a2d12c-60c8-7a16-b7ff-77da9b8fca59, 01a2d12c-60ce-7b22-b523-a06a601f50ad, 01a2d12c-60d4-7baf-b925-e62d731a9a76
- unit 18 is held by 4 live orders: 01a2d12c-60dd-7155-a737-f484767a4839, 01a2d12c-60e3-7e4d-8383-60005fb75f6e, 01a2d12c-60f2-77c0-b37e-b54716de79d1, 01a2d12c-6100-7401-9117-a96a23a7163e
- unit 19 is held by 13 live orders: 01a2d12c-610b-7778-8563-d54bd0cbdbb4, 01a2d12c-6118-76f9-b8bf-0013b43b03aa, 01a2d12c-611e-7a2b-ba84-0d0e121c04b8, 01a2d12d-53c2-76f4-9887-9dcd036557de, 01a2d12d-53eb-753c-9a9c-897e7fb9b5eb, 01a2d12d-540c-7835-838d-a8ece0123706, 01a2d12d-5423-7610-a7d3-8241fa5e1c79, 01a2d12d-5487-702a-a75c-7d9548f59105, 01a2d12d-54ea-7969-a499-2c29c1820044, 01a2d12d-5511-7745-9a27-d81b8d418a02, 01a2d12d-5539-71c5-b1e4-f46617111294, 01a2d12d-553f-7af5-bf89-2e9e6217ec06, 01a2d12d-5559-7638-a066-45cf2ad23b27
- unit 20 is held by 9 live orders: 01a2d12c-612c-79bc-a712-86b10c4fc9db, 01a2d12c-6139-723d-aeaf-21bd1df7b326, 01a2d12c-6145-7154-a843-4ae1149a6d32, 01a2d12c-6168-72a2-944d-cef4b15317f0, 01a2d12c-616e-74b5-b639-f15ca38893be, 01a2d12c-617c-7db9-b3cc-3b1e2daa64ec, 01a2d12c-618c-756d-9632-40be633d1b55, 01a2d12c-6191-79a1-8c73-cd68e486a8c5, 01a2d12c-6199-7499-94de-264f513e5fff

![units over time](units.png)

Commit d5aebba, windows/amd64, 12 CPUs, user scale 0.03.
