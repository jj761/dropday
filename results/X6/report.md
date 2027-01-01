# X6: are the checkers able to fail?

| Planted bug | Must be noticed by | Noticed by | Example |
|---|---|---|---|
| none | nobody | nobody | - |
| no_skip_locked_check | I2 | I2, I4, I5, I7 | I2: unit 1 is held by 6 live orders: 01a2d159-698b-740c-83be-fd42a6e43a04, 01a2d159-6990-7685-a9c6-4ae9fc7ed452, 01a2d159-6990-7aec-a4b0-7f851825facd, 01a2d159-6990-7bd7-b548-69c7c3e9260e, 01a2d159-6994-78aa-86da-f52246eac148, 01a2d159-6999-7be2-a40b-87ed0d9ad1a1 |
| idempotency_off | I2 or I3 or I7 | I7 | I7: u000153 sent request efb3fd27-152-1 more than once and was told reserved for order 01a2d15c-0c56-7e90-96d7-79e128f89f63, then already_have for order 01a2d15c-0c56-7e90-96d7-79e128f89f63 |
| random_provider_key | I4 | I4, I5, I7 | I4: order 01a2d15f-3231-784e-9180-530b537af686 is payment_pending: charged 1299900, refunded 0, but 0 should have stayed |
| webhook_no_dedupe | I4 or I6 | I6 | I6: order 01a2d161-f6c3-7bbf-b40a-d7ea3cf33263 is paid and got 3 confirmations |
| sweeper_no_lock | I1 or I2 | I2, I4, I5, I7 | I2: unit 145 is held by 2 live orders: 01a2d164-efaa-7568-8738-3da478f44b69, 01a2d165-0eb7-7c3d-87f2-436465a4b588 |
| refund_skip | I4 | I4 | I4: order 01a2d167-9adc-7b08-9efa-02ae53ee9ed5 is expired: charged 1299900, refunded 0, but 0 should have stayed |
| outbox_after_commit | I6 | I6 | I6: order 01a2d16a-1c91-7736-bd51-809c153f6d63 is paid and got 0 confirmations |
| soldout_on_skip | I8 | I8 | I8: u000257 was told sold_out, but at every moment between the request and the answer a unit was free, at first unit 135 |

Commit c40723a.
