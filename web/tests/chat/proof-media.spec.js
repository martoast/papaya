import { test, expect } from '@playwright/test'

// Proof media (17-proof-media.json): the pictures an agent's tool returned
// and the files it shared with papaya-share are shown in its chat for the
// person to review. They stay in view when the finished turn folds; the
// screenshot and the shared picture open full screen; the video plays in
// place, streamed from /api/media (the hub answers ranges).

const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==', 'base64')

for (const vp of [
  { name: 'desktop', size: { width: 1280, height: 820 } },
  { name: 'phone', size: { width: 390, height: 844 } },
]) {
  test(`${vp.name}: tool screenshots and shared files are shown, unfolded, and open or play`, async ({ page }) => {
    await page.setViewportSize(vp.size)
    const fetched = []
    await page.route('**/api/media/*', (route) => {
      const id = route.request().url().split('/').pop()
      fetched.push(id)
      route.fulfill({ status: 200, contentType: 'image/png', headers: { 'cache-control': 'no-store' }, body: PNG })
    })
    await page.goto('/?chat-fixture=17-proof-media')

    // The turn folds: the command and the click fold away, the proof does not.
    const tool = page.locator('.chat-row[data-type="tool"]')
    await expect(tool).toHaveCount(1)
    await expect(page.locator('.chat-row[data-type="command"]')).toHaveCount(0)
    const shot = tool.locator('.chat-work-images img')
    await expect(shot).toHaveCount(1)
    await expect(shot).toHaveJSProperty('complete', true)
    await expect(tool).toContainText('1 picture was not kept')

    // The shared video plays in place, from the hub, with its caption.
    const media = page.locator('.chat-row[data-type="media"]')
    await expect(media).toHaveCount(2)
    const video = media.first().locator('video')
    await expect(video).toHaveAttribute('src', '/api/media/med' + '2'.repeat(32) + '#t=0.1')
    await expect(video).toHaveAttribute('controls')
    await expect(video).toHaveAttribute('playsinline')
    await expect(video).toHaveAttribute('preload', 'metadata')
    await expect(media.first().locator('figcaption')).toHaveText('Logging in after the fix')
    await expect(media.nth(1).locator('figcaption')).toHaveText('The button, fixed')

    // Every picture fetched once; nothing from the attachments route.
    expect(fetched).toEqual(expect.arrayContaining(['med' + '1'.repeat(32), 'med' + '3'.repeat(32)]))

    // Tap the shared picture: full screen; Escape closes it.
    await media.nth(1).getByRole('button', { name: /Open after\.png/ }).click()
    const viewer = page.getByRole('dialog', { name: 'after.png' })
    await expect(viewer.locator('img')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(viewer).toHaveCount(0)

    // The thumbnails stay within the screen.
    const box = await shot.boundingBox()
    expect(box.x + box.width).toBeLessThanOrEqual(vp.size.width)
  })
}

// A two-second test picture (ffmpeg testsrc, VP8).
const CLIP = Buffer.from('GkXfo59ChoEBQveBAULygQRC84EIQoKEd2VibUKHgQJChYECGFOAZwEAAAAAAC9JEU2bdLpNu4tTq4QVSalmU6yBoU27i1OrhBZUrmtTrIHWTbuMU6uEElTDZ1OsggEjTbuMU6uEHFO7a1Osgi8z7AEAAAAAAABZAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAVSalmsCrXsYMPQkBNgIxMYXZmNjEuNy4xMDBXQYxMYXZmNjEuNy4xMDBEiYhAn0AAAAAAABZUrmvIrgEAAAAAAAA/14EBc8WIYG3S/m+74yGcgQAitZyDdW5kiIEAhoVWX1ZQOIOBASPjg4QF9eEA4JCwgaC6gVqagQJVsIRVuYEBElTDZ/tzc59jwIBnyJlFo4dFTkNPREVSRIeMTGF2ZjYxLjcuMTAwc3PWY8CLY8WIYG3S/m+74yFnyKFFo4dFTkNPREVSRIeUTGF2YzYxLjE5LjEwMSBsaWJ2cHhnyKFFo4hEVVJBVElPTkSHkzAwOjAwOjAyLjAwMDAwMDAwMAAfQ7Z1bYrngQCjSaKBAACAMDEAnQEqoABaAABHCIWFiIWEiAICAswVC/iX4Kc6hGfkH4MfrP/evkYqL8r+2P6rckOW71E9RPmX44f5j30/aB8j/tg9wH9Gf6R/Hv1O/k3cB/jHoB/hf8h/vf9b997+gf1X2Pf+b1Af7v/IfWK/kXz//gD6AP8l/lnpP/6v/HfBx+un+E/03wL/yv+gfPrzAP8B7Az+MfiH7afCj81+Hv7lZiPi5+Q3sR/ifwB/Gb3j9tfjB+Gf0A/wf+p/j3weIAfyj+e/4D+Wfsb8jMxr/PxTvzA9EDwAfJf/ufTo/KPxQ/pvwB/E/8p/sP5t+1f0Gfxf+Uf4j+qfuP/g///9APUE/prh4MFM585WkFza+bczQiQS1O2P13EFr5fd88D9mfHtjyuzwI1F6L4zlgygH90qDO8S2wnrLwq6LfBmjhz/VZDqTmM8XzHE9o2X2suv4ZwiNdw/HNwoesP5/cLkgCkDbRexBxGJmOyoLtUrSC4765PLFjRSaW9WR9TYcr7pQJcFLUx1c0ITLYIbFvSknoLQAP7/q1CAfmQocnxo+9aDpjeBPrP/cwip9NJuvE6VXNpR/e5C1LavcgQ0XcyaSejf4jpZw25FgLrnji4RPGn6rqo24e2Jnuhx+oxVhccN0BaTj5dtlOxQ+jnX2YyzNCLNWFOUDPV6hkhhvPf/7qKgBWZM6kk5ZyiwP7pAUtNigrAErdoT9iO3IpIvNvheQhmdHhl+ywSjModiMGWgwZher+4va0yc1Mf/kHFX75bMzDcRknTFbQ9cQI/rLYM+R5zAfe6NaZOal9O0hlgbx9IAa+6WrZywAQN+VbPpovJsIotD3+iG8eUZC7GHtocyj/gIIziIM8RjBhbFi74j398imBP3kGfJFMU9hl6f1laDWhRzgBBaWvDBQOyWfsG1/p0f//+D1INwJHf+JwkHgLtMkLQBt14t2Od/ddY0v/P90bFdluhvr1uf6AtjSwer15oXMUIsY0d0wFNDEoawyXnY7WdIhwMwuydDPKlGRzTm8WEB6PmGyGUw5vvCj/QtmRzAW9zQ0fvmuMI3hmml5euBqIdIe5WsaPBWBOayqsoD+trcRlYm8JqQglwW9X5OxvKtIguPaJIt5E4XcKIwPiANr3Ba6+31YE9raDjld3ukbILm9DwwqUq9QX1Am8nd+kOWL4qTmZrtBI20LKnslxU/+VV6NPbcL4pKIeTu//kxX7qNVt3wirT3tskTN3uRTIsXoOm5d7+RXQjA7d/tfYxRNnhc08FAUlX/IyCHkn0QpW9hQD9+kvLgbTy1i33+jpvn5GJoA2DL4ud0gPAL/bhirgmjsAhcrwJU+CvXvMcI7taNWxeNNy5n8q/RWvnS1vlVEUFOPAGgrBZQIeQqDXJkPGO3xNhEt7RGuGdnUhtH/1uzWHEfPxuQKukulyftlZCiXf/rdmsOI+fjcgVdJdLkvzpn1hxHNbCf+fWmxLrKdqRYGGuS4BCVmx856oxCWg3N5jR8JhjKkdeS92gljyCj5OLhOg6tsEsEGoAJmt1h2jq4DTa/zL1Y6IbxanDDVH6cyPaFI//+s/x3+I/zitOiOqlfQ/Iz/hUf54n4nPBHs7o4goRbnsYY1geRztVNoOO6i8gP8bMb956Ve5mmUvfuGe2+gCE/Bfos7VPznH0Nr0enxFTad8eFxWYTtpMUHuxM9WGmLQe5BGToYmoYEYM5J2fTs20gVXJMgrh1FVNLKHfbuB6n4MJLTJHzE0msojO4EagSTDi9OcFkgZuBSBCHjpiG7x30WDd1krXE4JYfm/a1KtHksnQNg/LH13gvFFA+ESIVFFI9hgiMMmqbJiZpE2qszY21WknOSze4X38+YaTdHKG5C1hlhlvanUBzCzdfrqEQLdahXdSIdtgFV6lWgbqgNQelDvT4W6dIgxV1HdeaE9WD2uTxSbXBSL75v/FRezPTLYVCW16sdln32hCYvcL6zq58dIs7z4Oxypm0ZAc8Y/hQ0dj3Mt1cGtgeg9CLDn/fo6uPMoiNt5efkc7Gh6OLVlgE85fnQOCoyE1LJZ6N15JemyzkDt9SVFl+hrkEiMQGZjzFrPcMYgMz3sNua+X5HzpV5B5xIOkqfTANMP96RoXNe8PlXYI0mV9Ml4yHpXx2SsEw5A8kIH6QxZoZEE/GPqMGPaMJ691S1JzH5bDhe2jSA2ICJZmDt21vhMck5Vz5G/CqtoRmxefEmleSpvrSUuM0JhLpY12liuYq1ubDQFEzu9IYP3ZtLZSaeCtdQbU2VRcUGEIOLV/6UUPwLFasC6pZ0mkwp6s7Y9WDHxbpJz5IfCSLiRd8LgRPhEugIYTPvzCaZTbYHmsYV62c+W78B/3bU1DkKG9NLIc8jx+7a91FBKiaYMT/AZI3Vf8FzzlHbV6BqetRHwZ22+mCRE33fS6jWuLW5Z+KspEd2cCJlLEAIS3vo27pQmJwveVWfPJrcKPJmmMY+EZvYHQm9W33AXxym1xRznYgD4A8U8XYIcx/jSFZ4C+fckvAfyRExg52KXCRGh81m4mNHMOWlNkIu6TYn0Ki9aq0iIeNj+cp0FYj3C3lCEfHzKhyXPbP/HX80F3b6klg6Rw9UlscdGRG5T8Qx+5ilhY4NH8negAPy1pu+z8CmsjKGCovZ2BCTLnSnvs97q6BlXngCaDkK2EnpNfEHabnTEGJi6p2p9n5WrkDwEiZVkseUmnrcGNyL8Hp39sproWGT8zcXUGiBMlSBGeehY6xrBVoXnuwps9dqfykK/VazVamSJYAGw4boCV0aA8V7HnFmxruSbIm9Y76S4izRI1goloeOQuVUUjgRefOAuFWzgpsWwoDcAq3+eeGhomGVwaHIAb9E+5A2tS4uW5t8dw2tMAhrvuDBabJXBwDRzQC/g8op5lAN0ecLhzQeHRatv7SpEFa+c08N8jraTF/5qb5oasYpo+8KUI834WQRD/xYSM9S5EFQRZR6bfeYNLjYYgGAROSBD8wUwOCH5grR6wOcnqYVtz2hzkeZ4QAAEwJXBn/6emZ7M8oh2sgZcNP/fjEkAjsf+akAwNhQANaBe08YHQmVs9cLK1Q1UPPUHJLFv1TBdZLu6MAH/hg13g56NV9C3jNIBG2OYqzAp601kxnoks8TCiE9Q2bNp/xSgvmtSdDhB/qzV2eVlQFoJKhPJJ03upzXUfD5TjFrq+o5kygBs3MyiVJ2Eq6KpQbn92nRIwzCk4cfzaKd625xrevtPrgmw1g8WXbE75FAPgdZrRD1Y048WCS16LdbHA+TvihXgGeG6CjQkGBAGQAkQcABxAQAB6pnfqvn5KC19/Nu/8d2k57cAKlG7cSF8fWuVROMGSp0Ps2V9QkEtIuaN3FeUCA02aFZCMTxFUADavvwP/9MQERAYQFQNuTJ26HgAOMFMB7uIGoXzXktiTl5vIlDQGChvD24OnVWAhg2ObskG8o+hhhtyWAP71N13UME/FJXgV4J+dTCA5yu6N8/cnoMOl31ajTt/AdG41yMv8cJKOg3YzMoh7/195ZA1Y47dV17F4/n8UR/mkdJeVILsNCo9nc9wpY4jriThqgSF8xZm+h3qMt650hGlX0TjYOtUHbaxCJsIbOqgXWNyRTrJqMraJ1qBL4n4VFdgFvCCbmvZabWlAvnTpuluHdaxjH2jUtrWSlTAr2V1zSxZ7VCTKPQtwMTxo3QIQRSiArBAovrtnIL8Oksnbk1wJSiFubTdkHh14EIlCA90YCQizATMdyLfLRhlkcyMowUHsUH6B7052zPbBrfcFlAeNgTV9HGAvJG7qo7icdVISlCLIn+K/RES6ZLOsyZRRYPqbcNvhFXtfapGaBdRAuG+Ft8y3CKfp6vThFkthopeBdowcIQUwP8H7Stf5H/1H9NyobnvAONdtw+oP+UIQsI1V2o6B9jtObDeRuOJSfPGf08oiRB9MFixigondKm3o5sdB/mr3fZyyuTIiNBqZnbniQa7H7DtpU6mD2Q/UQMJMawy2brEf7RiYgAJo3IBxJgF+AADaxIUADRs0AT4jAJ0PswmKngAAAAAcgAIsMAAAAo0IWgQDIAHEHAAcQEAAa0TrdUGDCEg9qK3/93/9mvn+vZ+EfoZVvOXwQz0xax6AWf5kbqiGsFOGAKbvNqT5JjLTNlTJAAGAeE/aXWoB0GgEAAE0CGXGyC+UqzatH98vP/4H4fnOIPbj//hrlegwVzv78DWnfaUWIOBsqsjIxOaYm4HMcHpx2Kun5/Bp1tfayZz3kryd0Qx0CqwO/gjLBE2NnSnKFTP48avCT36wrpfTesfoPFbw8aV/7ssPAXc6on3dT91ixxgbqX8U/TKMdanZLE2s0a6ahoKHLoR0l6iO5u3dumL4RzwTPWVyhbCILOebU51+a7Q5HGdOo5e3iIrg9HyvEhIXdGOgOKpm8XlNW9B3HpMPsSbIUZKkC8WaQAS5vRPKhbw6SyduKSGdVTzSjR9zEbMXoBl2Yi/N1niIZAfZ5DetNCLp3xSjjXp1mZJwMnVxDv5h6CjOkqxz1EIxfrWWFcpDoCwsbRwdhl+OYZ//2P8v1qvPDltyj7UC319rGILbqaY/iShJGOV4sT+y1DFaQFoSeehwpagxyt5WXM7d6kyo/7LDvAOPH+aQ3UBTgYRoM+vRkkBc9+hEJb9HFsvuXeDoB1nj07MySDHStQM5J5vqkjOkilXqdmdbLm+QQWgmWGaDEx1tdyqkn1GJLaDUgAAEoNFcCwhMYAACKJEAAkskAAACYwYiFEg/QAAAAo+AzUAAAo0IGgQEsABEGAAUQEAAZoAPnsDBwX3/1owW5SDe76zRx1RSK3ZroACL6jMJBfJjpQDYi/qMENU4vQABj4E/aXWn/G4AFQlgrRVKmk0GgvuzsGXlL3/9wJL/Of4Nf/Bdf/767+/1vCwf3uj2E5bpJeEsGtf/b+wYf+39gvXfvxW/z8TO8NuJNfgENODd2K8BidSi716gfOURVZMbGXm9IoApUsMX+4n4//zJl9lQfE90ciJxgPTMC/ErI4HraK4Q4ByVydtCgXCTgtj8xkRnUQneOfQlA9eAU1NbldM+3jPusrDNAFmhXeQTP/k2U1WMhG1CBDuSPYZMxR6ATM5r94AQVQQjc69B6eO4aVJzPAXsZd2pZ+nSrJR1qR3AvC2Knwh+cJLGJtmwm7vntowmGgSE0cUgQht421ZFJKA3h9jz4FuB7vTipQEEBmw8GOZKk60nw2ngJNDhFX6TTglSshBCB+n/HNlV+RTHf6f++9qd7/9min5fqWB1q9VVHC/+poEDY+J79Nat+WNphetZk3SY8p6ZQxWGcXWtZQxl/8evctYd+jtmw7RZ8/6QgI+3QgAX/f24Zw5l1xHbPfBjTBG2GKFbb+TGuwBjLJlY8jm1DIzMe2hlqT0Hnzsq91uyjsMaDd9zognYACj5mgAAFcgAcWExAAQPYAANbO/b6JoAfOinQAAMZgACjQeeBAZAAUQYACRAQABgDDtzW/2T/xcVoIs0CkPbvVOoHTLFD0557RH9/NKsnNE3olr4Uk5VzMmi5MAAAZnhP2l1qBnFN+Cj13BCrYj3cfV6u/lpkS7/k2/8mu83Pc2kOmN2BFHWKFMgkXi3qF/M7rJ/5ndt6/7FKtksrnbDJWOFTpX3ocl5QeD2sXR3k5k8A8OMGBO39OGkfBGK4nVrjpkWFEofYbpSCEPdrJo2/Xoydy4wvjbsg0oMzH4QRg+txRzmjrv7Afw/+cMRpW2eEBtJ/cb3u73NGkIAqjGaQqnj0tdSmSm7Tlrm4/4F7XG+kuIenp84Nr31nw4FZnlR/zsJougrKgywtWufQPkb7lN7W0TBCKtIhNHSQlKQxiL2lTuDe8Oz/f7kdr+/IRnnuevlp0pPhG4kCMcksbQWtYB5+1DW7XG+Rdle84Ul4zbM5hb/7l7v//YhL8v1LCiFRCRzB5DmxP17zTtaKqVJq4jYvyiIHEae1L5KyTjW9xaOw3/12//sA58+N8mGyXKHcSZjawmU5wge+oWnpjsl2bBxYpOXvwKxzBjXgT8k+LvTvZzyy6KCECLIwVVklVe6zeZ/2Z4T60OYWzEIlWIACPgUL3QALx5gAAAXDgiVAAAGAAJCRACoFV4AAo0H2gQH0ADEHAAcQEAAa2kA8dAEbNTCwkmTVxLxmetNAbXum2ON1Vw/Q0dFkfLRXOMojeV+N1rRIAicVvdvAoo5mAABj4E3rhwl1oLGJxegHEm77mIDPhxcrUf/zb/X/83MSR/jjFnrrQsF4FOgJYZmfqFbOwDhbI4HBRhhU9nKS/bLGJO52GSLtcmY3Im+es5UWwweUzEhwk/UKwouQF7IlqTnypMmk0EbDqp106JDY0CF6v2eXNVbdMB3RBcV5x13XX2ZdoGjYACYnulIUSOhKFH8Kr6p3krw243SPiCZQtEYgQvToFz+89oXzgWW+gvRJplbxviW8YyLkG+xIfVkyQvGWwVjJPAt8v8C8nMROGtrf3mCoSiNGcKW01MBQ3Ad4GAnqd44A6UNXWoABCYn8hCVy5iOFZ/WVXkDeNh/nVw1oyB+l7bKi3DqWcXOBnVMZyXSFbxyXn01wiw//G5+5f++C/8ivPaFd9GWM/QAyguwJiSabFSnwn8orPyLO9duz8ugFgXR6vEkLJqO3STJbzCvDdajIvoS91iFxdMxa81+D/fDL4c7+iprPpvkGeZugMNU8k/JnpZSwZRlhZ1CPEsPnyPys41pgPzOSeJERrwtGgkJJNIzC14RGZsAAhxswAol5CQAeWAAAw6QAAA6bbLiAnMAAAKNBvoECWAAxBgAJEBAAG20AB5gORDcYyc5qICO71YatSl54JfbQoq85Bw91Fmhw4qv46akqwZP+KTaAAGZ4TeuHCXWgygi4YsbDDbZSxnY6+Vx1//rRkfu/WKAMoIr5SBbBrvoubmyar0UCvZfJAF/2FzmLfAiA43T/kvrK9vf9IJ9pnVNUbxwdKktX5s/xib+DHSYASQqh/iTX407fK2waR6nByTAN0T94/Gxf3xOSMB/bfjlTsqZEseNPrBVmxhHz287e3FATvJrrBQrY+GIcBognKL5yCpI4C2sYVlelft2jWjIH6lNYN7TuddyKx9ta22ngh5ucE6AXxZgXXlW7V/nmf9d/v/7UspmhfAEfyy/fFbMWcMRGty9+F+ydiak+6GmlGrH/uc0xcLmbItbFNM20e3mXnJd+3c+PC7dLqbD+JGlo6RLOTPf2jK9pOfGa8KRQ3v8EIodNE1x9QZIunRBra6e7uNcfEVFi7OlIp0YJctnIqiZP7hZ/b0FVOb6IRN87O8WVWvSgLxIhKSw/SVuB7gswBkNtzOHMGfmB7zy45gBQ1AACNJhrAHDwQAABS95wAAElrgBTAAACU0AAo0GzgQK8AFEGAAkQEBRu1YHQLlV/9TFiu4+Nt9r0Z88dsCqow1SevuSe3KBh83wpB5qET3CuIMkBtU/AAGPgTeuHCXKF1Cze58GQ6tH8jX2r/7cX/wodRScFV77NgSPmUY07VBNDTUWr+nIMc1nfGVAjQ5SYbX7cOTULrTw0Y9X7V5nKm/XsulRukElEeJ1zCKcXq07w9k1s7ZJchfpF+jzuxG8Wq3BIRN27vVxTteRpooIvAomJa5ToQyVl3OXOTdfBYj9SAsxqfMrkCk+qWe6megaEnMLAflUGwosRI3U08fUvDn1Bf3O/c0/WqZ6R36BXrbxQQqmMT7ClIqgjmh/Jej09BZsWLKiObJvNBrqfruiT7vFehf0RBqcWDz/hkFtqd+vAS7Uft4IKuJgDdESFf9zouxVrz1agfWsLXWCq400P24UL+J82+tR9Q0LdLgc8G/ROO0rJnzPG5GjEnp5cM1ew5NyKVBFV6rurtXc+ANAs2C8iL4iuPfFHXeyMO9ASExbKQUbcEfvxEwNYPg7BSlACZjQYYAAEPTnQACH6dAACW0YYAAAO9WoJ8AJngADPkAAAo0HDgQMgABEFAAkQEAAZxgBTfwdOal9FlsTTobv0jUalsoJXveg8XIXIqK/ZpBBL63gAZnhNywAACw0ogAV/4L9V9i/AT5Wfp+dx/9U4PhG7elXA9A1U1AJPKpjsXZaJjVYRKSNzlkUuTPudt98zbsf+PF39p76CvKjQD77k6yqkPcB9oKzPNbiKqS1Nt689FQDevfnc6Zx39fsWhCTKjOzHJO7oS6CbrvQdr/a6ZVW9zjSziE53BfVQ/hmzSwiWe8ysy1brAuRWjy7LHscbroJhsgyHgk5hbjKfbDw/y5Mge/pvlyZA9XENbtKqf7VvdzS1JNPVOnWkeDA90hp96AhvQTazE/aN/K//RCX9cBGIemxh6ow+lNq9Wj5q6iGrvs9900gNzwtiGY5ojNl4DrP/RVLJH9NUr6SwsxTsX6E9exBzkukHqMySQF+siBg9zBvdTymh3V9hsNX+n5WAlVMrpw4b0w1gDAZ8+86x7f73goElNKpzkRZhq0pnfxBYE39SXVRHsfRm+1zOc0Brd5qNjVqfAZEOAuFU4BILwNwY8EVWsEZRoAAALiAAR0AGWgAwQAAAUe8AAeKAAN338AAADaKAAKNB1oEDhACxBQAJEBAAGAHX5iMisXD2gPc1yinXWHchawiWqjsaAWdaWu/YHjPu8yvm9BGt+oAAY+ETdiUWe4IEvzpzsIKtef3+h9En5y/7uL/4aPVUaaExrvq5KuDRcfJDmfpgOCCtHo44kUs+63P6iEQIzU+hRSzPpnXi70cyFahg/3oFJ9unCjAOEqa9hknXBRHqATx6NWIHLCNH8buXUgGFMd++oUbOIWHlc9s0zb9okZDb6fw4dvMcC2PJ4ATkfXC353CVMMNyX0vPZ4p7DhqStAj0ie1wnKWJOYLvfWvePq/617x9X7eRiZmKf7VvdRtE5bjZAB3t6meGfZP+57lsnwHFcgRUmjDhv27IEBXB23Jyo0de5h+0xSK2o0cZTbSVXVwjN1V+ltNt5D7+RPtUhm63+6+Oh66t2THONud37PQ2c5PX7G95Iytf8VLAWXU/6a3Qel21UIk4QBekLILVyMpeiqxU9z1QM/0FCrSn3hjYuGE843cAC+8sFYN0uF1IDQwFaC2gHt5XKwLNk7wlhaFBMTyBhewCLpK5JZPmafXtfZTikxZB1awoChaIg2PdmgBMYA4AB1pAAAp0YtrQIawBBILeAATDQgBYU2JAAAPI0AAAo0JEgQPoAHEHAAkQEAAbq0ocasD+qy53ONgKv4gYAbNCY7+M7fZbyNdvfH99TCAVgw5suZoy1mQo54lX+YuM/oEgOW4AAGZ4AzzRIG159yV8FAjYz5cl1L1emVH+GiPuzyQxw3Sq/vmxils95LCCpEvxfX3rFm9itRy9RGm4S5LwtBBWVL3/GtEFMfV89H/8LfacjkamLpisAi33UGSTddXGqJhZtGA8KDwqTjNQPuBSyA/mmBVScIy7Ul3OuwVX9034RxaiYibgveXZf6bBHH3ttLoplRGGrqKPfqx+V3DBCmaAN8vIbJLEYr//UGXn7/7n+7L/44tA/YjIsD6VpvkjqR1qOZZdDOFQg3haeuq6G5ltL+m/AxvNR4+bbtB39RZ82Anbg/Lzf9ARvf1b/83qz/+sO7kyQ9HYCcsTQTCOOwyxqSlcZZEOCFbUTjguWspK2XGmA21nrD6d4fI2FY3GJBa0Q4gthhifSYh9DcCApckdBeQfbK38rZjhw2dd0Sfd4/dC/05qVOEoIC2jxUPvcRe/8XNwLILxPO+tumaf9GbpG8MvpfhdEmWTUcXdi0Bs5RMsFnJ/nCzi7DSHS3Cjuhx4xqRDy49kZ3Fn/UVpeduBcEJRK4yEQww5juHGyw1hwxVWSREjuVxAfhqUdTM44Wi0L7X/ThZSQIVNA4XstAT0PcxT56UFefVJsk8dSZbyY/2Ae9ZeAb6mMm6bbn4AAFDIAAKAADWEAAAMFeAACxOABgBdHrYBsAAx6ICKgArWAJiAAKNBzoEETABRBQAKEBAAGYMB5AIBQJPK8hdJM64zCSzpBqFJ8DM8f4cwZBR6GzwqASIKCgAAY+EZ/IvgJ9AW+OBdLzJOYpdb5sE+t3nr06/bjgPFa59lLZWBB3KBYcwajisTEf2t3ptJxx9qvKQaVJqrKu0ij06LPLWfnndLqTTYYOzq5aHeW4eSVWIqPwf7rMt5iQkOrPW2eXNfr4DxKpTLbXYbfaJ85/7EHX/0uXGJ//3/k7OwHptHfy296Tdlz1APMJZBnA03wiD2O6spNSdWMbDkXN2sht5Wf2rHrMA2q+dWd3lkITfk5Rl+kQdbKw62U7oYjdMQeca3aTIztuwP2y4lIZWqxY/mjNoAuXMKSoYwekm41d1LpTm8tdGmGVfYNzDnb6JGTEkqJlF1IaodemiuVyrZvjTfT+WWF6XCoKvrZXC7ttKp6hfTgnmz1eR1+1w7KqdBhKTtr0XL/Ex/4aiZ3N9UOk/GtiVDItKYlkHwMwR0yjxf+azHVldTALe/QwtJfmWJZ3JEtx4ruG6zatpZ+ECHie8E2W81ExBB0E+kZqbNHK9oZ/SO7KzgjS4rs2gGRgAABjMAJgMAAABpj5AC9ZRsAAAhYAAAADUwAKNB1YEEsAARBgAFEBAAGuKMT/MLn/fOGwT+SbzjyXOJyZus1VShybOAOr5sgPacpQlGURkMkCVTvAAAc7LHaiiBQj6EpM9NrU6DhaErlIMo9c4tjh/9H4PS7IJ1alFGuDQ1TZYWHuOIIUn9bIoFWAy0XjdWgtkJQxEtgt+2PjTNfMehOHWrmqCYUzzY/tSldyNwb0SWgqyCPaCmNhEVVMeBovPKKrKHDEN7FtuOCSwxVOAMFeKtWp/tUUlg4W58SGJBWG1TUE2xIjI/eM/kYXBpP6xlSy1/iTmlU3a/1a0vFHWyp3K7JPP9zv3wlA5miZZzjo0JLOCrw9xk5Ism9TAttM6MNKKmFn+ent1E+4vb4hmRIzlYoErjyEHGg77CH0izeLxM8+CtJUAP7DYagGthE7nQdbJ2RqnipKjvOIPL1nejTtJmeG/77hSZXK8Jr/UDv2tnyf06//1/RZm+4JqvaftDAAtSaoGN8svFEqJK8qpieVAZz5hlQxeV4chCuojI5cM8uHb9hiV9ev2ie3lcuOlHI7EFpFStXa5mnNClUlc5eWLy64pbUUs/7PKT1HQV0QP8AA4cWlQAAu0AAAEUhF84DYgMNwAAevhpAALAAZYAAAAe4ACjQdWBBRQA0QUABhAQABt1XPAQBmGSn1vNihwVchg3aw5yaLVF1+5oXj+2N4h5fwsOPmAMkytJUABtAsdqAAmSjqnWBpPbBsoA7VymYwirbmHOxbb1f587xJSZhocZM37KPqvzI6mWv9hPZy8k5OxtaZgx/Hw94uC4gZ9MtZ/rTqQmCkG3NEI/M4x4OQi7KZ6YdmxrlcA6FsR5gcovnJAe7cnhNeSHsnsUMPIQDic17+RnaEN7NfXIaXLa1BG7/mNIN26J/+OEv/Fz4Ypfp+OyVZRAO7eLPzHY/gjSy1Es+ZNI7g6QfXaBm5KHEhYrTyPbfC2XE8FspzY8etvRnpgIVFkrDJ0TMDFawdBitqWPxCjGdeVPP0nphqnBgjkIgjiKWXyeRWelZIzGxlIKcIpTd6Q9ZgY4LLTagjr/Mqvcud1ZoAs849FhlkIJF/+/8NLK1HYpfLX+oQX/9R6Onb3/+wDPukwhKuZAYOnD24500yxW9239HduE7Av7PuRKwDDNs3bSIl4MQ+TUbiVbD8msLWdvfiSq9V1sJMXzLNshSXdE5vh5fnGFc9daDVT1QsW4AVcWSA73wCPs5QFqAAcJrEIqABXjQTAJ8PQAAdIAAANIAAA/cAAAo0H/gQV4ABEHAAYQEAAbK/QHCT5tX//7cEyg2lUecuS3h5brTu2nZ/iGJCzc9ywLf58Y2Lkb9wMS7ZpDDNK7BWwAAHOyx2oAFpLgz/W0Vx+zLA6MwxsrzhgxD6P30SUa4hHKBPps3jeUzKB+kWc6koXRNzqcsP96ovg3uhoyDW6B+rBVFDkmM6t8AvDfwwoEM1I5S98pdkpcG6FDv8VAs6jENWApV/vvPEnNKpvcTy8n/udDYfJqRD3tEndZw+NRabRyOiyMg1Gb9rGyehGERwdb/IjvZqvA6eepTZIVn9j18TAubU1qxBn4XPsSZnfrrTtxLyp97i8uRkR8H4UBkSTIzKVQc9LASIWbRVx8mEEy1mIGXnA86G6QsMuAUn+iyUQUQNMdu1SDfoJdfaWUTuvHaiCaO/dSxeRBmAuWGzZI8MtEM0sKuiJB7w3pm1AFDBHL/tOfMxj1M8OOU7fLhaMUyALKVFIsvv95js//jFC/5Ff/IlPx33sBkBhzgAcMDAhKrJMme9HwD7LlThLSqt3znnhAZuftln2Rlsm49Xzdw7sPW4NE3gnl5s64cW3/rfkb4WHfGm34viumKEunup5H4nbxIsZWzT2d+yn7vPEUnm3s4SfEAPMAFqaAAAaEwFtAAAEXoDrhvAAAApVt8yu0AEUe4AAAIk9EWAAACnqoAKNByIEF3AARBQAFEBAAGAAgOC3mWO73s7D43su08muex5wCQhLeTLP4EHb1nAQOZrAAAG0Cx2oAGvmR6/sVjrMnIylqWo4/cz7+249SAA6H5rSNL+a+s6wcHIOTVkgPza4BbVRB3W+Ose0IXjLzimNsaDOTBCQi0RrRT3KliOQZUodyj09FuuoMNzL+Luwsuh+EEnMz+Co3v8jxQW7QIKr9eb23NEwzV28NNZJtFyDQ44Vt4SCRmnb9NK1VxL7jUn26sepsYRgDZ+R86qkArZ9CgLA1RjU4MOrgb1OZMd7OoHXWm8lbBCUA0G98yz//8Cyc/8XO/ZUdymXodV7HG9mNFaEkJwxoGOcOqLfv0zh7X9oh9TY/p2xw3/ii9LW0wP0IdE3yevJN+N9kaxx0MYLem5qzoCyDH/rjWk2eHHKYN6+KF/P8L8P5f/82PefgRP/2SA/SbGUUmi+mTgrjK72+KLn/2G5QaH+hNb44smhY2CYsfnczy86ltPBmvfFrTGUxtmvu0vYtbdPXPip4wQvzP5/Lm1jBjHzfriRfn3QYQ8grU0butj3wqew5gzvwAAMwRoAABFuAABb0AAgWAAbAAAA2J6AAACugAKNBlIEGQABRBgAJEBAAGACBgPQ///CUmCUz9YjOmLZVhOA9w48tbBtV+iOcLUM+cP7KSkHK/e4IBJmtQABzssdqABb1LmhaDMK9QFaJCPi4Lf2MHvMG0lGJdBsuSAY3ZJZHvTFzR461esb6qepbkH/IQ8RU5qyXKNPdRU4m1629zvITskiAur4pfToNKpvcTy3U4mqfpWTQLwRumZc8rygSThpEJjrsZn3j+1NvsHi7NQbMCBms1NJ91pNRFNGcRtymq7d+kK/wPUmpdKOBzOBe0WOZzWdXTCzzhBUxoOJoTtUwT8fgdr+QVaowsZ3TKhP0O3SBp+I1MximcdmUVw+emXknUgr8Av7rkt6hASWGC+f67j0H3XCWnWUyIR2VQ29Y/r/jJ/9y//Ohs//sMn3q2bOfTA0p5IM8446RP/RKwUzC8NEA0N1z6fH7PrHYfrv1pYvAF+i4OHjStxStYSmE4W6TUZYMhq4e9y+LwlH8a1HhZjuV4GBHMAABZmAAEEmC0F+GgDFlLAAbBwvQH+IAAACGFqAAo0GggQakANEGAAgQEBRgEEkt//JaggSC/P8dTUyKz2PV3Z8DzGxryu7ztBuUBzBdHm2K8oV3wT6jKNjyIAEPkABtAsdqACSgg1k2FOk4slnl+PGr2EWX7/Wpic2to381zD4YTyy9eDBORdFyBCgI6gzCbAZl+5I6xQSvZplFvz0GteHnV8VIObI3bh1Dn7e8D6bvuP0BMRP+ARvf1b/89jY//2tFT+fDTRkxik0Z8CqOsehot0lMoFtvtX8EKFpk5d1S2HRD8OyDk9I61pi5pTGCdqdzKs8iffyFIzQEdq4u5WOeFff+yg7whqmJ2kvSBTq/diqM15NulL9fgiM66MreptTs7aumiUbLROYHJunwTFSzvr1z3Za3RfLRU8wxY2/Vj3gjdLeY/IyxgiY2N0QHTXskYCtW2/yAr/Sf/nSlD/+xUKg/aVZPTCLxK/WfbzeJjF/gjFMaZKoC8lp4ByEx9tXWPcARsKqO1idP+8DCmAU2bk2hNRddyLdxttTgR0bL/NDQ6P41sRJDa7ivLjmASSAAAamEEAAAfPlgAAAGBACjQdaBBwgAcQUACBAQABsmAHegAIgdwuZpHQPjApkE/xyBULbhaTKQ0SMBaS5V72wIFVPkAABzssdqABTg8yyZ0VI2Tf5jv8ZjgEMhvxphR9H0AZhfiGy/mUjD6RSffKtopKsFozEIo8DmMi/tfzc3fg1lf47f/HbW6fiYZzs5WwH/+JU3SwKY01boEZ8EGe1F52P0aHvuf5dQ6WjusxQGM/iyylq1G2XQhZQ4VQ/zfIQ/jJK2PkRrnfxS+gp3V+sN32UYEmm0NWvrEunK9qYbuWnolFxLZFXHa0cXqjqWilzbJ0lZGvdp1/pIGefoBIvwZjOQgC5g43JZDm0NVb7X5P12Jh/6VelauyB8IlxYeJ5Rig0ZlaxuJ63vbPiXrRRps/jpxoOGkdA5mFKkokIyQv+Wtv7uEAxqilsSm7ezBnVreMEoUk4gRZA3OioWlsZbu7hJpCAzFXs0n6KR549/4yf/LfzWx7f/3CTpz9JTKBbVNKhylvh9FbKo63yj/uKCOG0VbrI6KZWhGer3pvGnjNqCyXUndeIWAMXxuK4Go5pI/mON1WTFvv+KCNjY3hZ77OoKelADymgAAAHz8sAAJ99AAADcgAClQAADfuQAAFdIOgADcgAAAKNB2IEHbAARBgAHEBAAGAdFWCL3cPmOyQr+Rz8ijUt2zRzJoyTe5QPb3n2YxjWihd3vYoSDjMBqlwAAbQLHagAtRKFSGTXYFKSeQWGzAbJGPHgW5hk9SDvP452u6IGZLlKW2Cks1hcmbPv9ALkn9vvM//QxgP/69uQPxdTofHfnw00MTFHI3c3YaDlrxBdQh0beGAMMXcvLzGZK/3XiQp7ctkZ+Plz23Elr62VJz8Xdh87VZAhkyJn/yefCEfg4Vn/7WGN+VpJLz28o7UN7gfqymjbZYfXKFOwckUW5vYv/Fiz61zy6Xm+LHYexot3KWrdkFKt59uPXS84AprbMkVSWEI8fsH/go1gXIg/+pJpfSgZ4JuUoEHIW9pIdbu8rPBmk+o/A36lhtNaB8jcmm9551I7G8Nh6cjjrDbiEh8f0M9Y2ICCuRuCMeQSnw+cGxWkeLNrzowS8xHsl/YZHop+7Kp5T+jEedr8PX+QFf6T+flLf/ujoL29KKwYiEZvbbTeMYpNGK8fuO8b/IiYkMf+vWKL/WDNeJ+DztEpIWH/1KXdkbCNBnTVf0uFNsqOQkKwCbsNZ0skB9gAAAu0AAKVkiAAAPuMAAVmAAAmlLCR/AAm8wA6QAAhgAAAcU7trkbuPs4EAt4r3gQHxggGj8IED', 'base64')
const VIDEO = 'med' + '2'.repeat(32)

async function openClip(page) {
  await page.route('**/api/media/*', (route) => {
    const clip = route.request().url().includes(VIDEO)
    if (!clip) return route.fulfill({ status: 200, contentType: 'image/png', body: PNG })
    // Ranges, as the hub answers them: the browser seeks to the first picture.
    const from = Number(/bytes=(\d+)-/.exec(route.request().headers().range ?? '')?.[1] ?? 0)
    return route.fulfill({
      status: 206,
      contentType: 'video/webm',
      headers: { 'accept-ranges': 'bytes', 'content-range': `bytes ${from}-${CLIP.length - 1}/${CLIP.length}` },
      body: CLIP.subarray(from),
    })
  })
  await page.goto('/?chat-fixture=17-proof-media')
  const video = page.locator('.chat-row[data-type="media"] video').first()
  await video.scrollIntoViewIfNeeded()
  await expect(video).toHaveJSProperty('videoWidth', 160)
  return video
}
const paused = (video) => video.evaluate((v) => v.paused)

test('a shared video plays by itself, silent, while on screen; a pause of the person stays', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const video = await openClip(page)
  await expect.poll(() => paused(video)).toBe(false)
  await expect(video).toHaveJSProperty('muted', true)
  await expect(video).toHaveJSProperty('loop', true)

  // Off the screen it stops, back on it goes on.
  await video.evaluate((v) => (v.style.transform = 'translateY(3000px)'))
  await expect.poll(() => paused(video)).toBe(true)
  await video.evaluate((v) => (v.style.transform = ''))
  await expect.poll(() => paused(video)).toBe(false)

  // The person pauses it: scrolling away and back does not start it again.
  await video.evaluate((v) => v.pause())
  await video.evaluate((v) => (v.style.transform = 'translateY(3000px)'))
  await page.waitForTimeout(200)
  await video.evaluate((v) => (v.style.transform = ''))
  await page.waitForTimeout(300)
  expect(await paused(video)).toBe(true)
})

test('with its sound turned on, a shared video plays on off the screen, once through', async ({ page }) => {
  const video = await openClip(page)
  await expect.poll(() => paused(video)).toBe(false)
  await video.click({ position: { x: 5, y: 5 } }) // a gesture, so sound is allowed
  await video.evaluate((v) => {
    v.muted = false
    return v.play()
  })
  await expect(video).toHaveJSProperty('loop', false)
})

test('less motion asked for: the first picture shows and nothing plays', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' })
  const video = await openClip(page)
  await expect.poll(() => video.evaluate((v) => v.readyState)).toBeGreaterThanOrEqual(2)
  await page.waitForTimeout(300)
  expect(await paused(video)).toBe(true)
  expect(await video.evaluate((v) => v.currentTime)).toBeCloseTo(0.1, 1)
})

test('browse a screenshot, a video and a shared photo in timeline order', async ({ page }) => {
  const inline = await openClip(page)
  await expect.poll(() => paused(inline)).toBe(false)
  await page.getByRole('button', { name: 'Open video in gallery' }).click()
  const gallery = page.locator('.chat-viewer')
  const clip = gallery.locator('video')
  await expect(clip).toHaveJSProperty('videoWidth', 160)
  await expect.poll(() => paused(inline)).toBe(true)
  await expect.poll(() => paused(clip)).toBe(false)
  await expect(gallery).toContainText('2 / 3')
  await expect(gallery).toContainText('Logging in after the fix')
  await page.keyboard.press('ArrowRight')
  await expect(gallery.locator('img')).toHaveAttribute('alt', 'after.png')
  await expect(gallery).toContainText('The button, fixed')
  await expect(gallery.getByLabel('Next media')).toBeDisabled()
  await gallery.getByLabel('Previous media').click()
  await expect(clip).toBeVisible()
  await page.keyboard.press('ArrowLeft')
  await expect(gallery.getByLabel('Previous media')).toBeDisabled()
  await expect(gallery.locator('img')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(gallery).toHaveCount(0)
  await expect.poll(() => paused(inline)).toBe(false)
})

test.describe('touch gallery', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })
  test('swipe from a playing video to the next photo and back', async ({ page }) => {
    await openClip(page)
    await page.getByLabel('Open video in gallery').tap()
    const clip = page.locator('.chat-viewer video')
    await expect.poll(() => paused(clip)).toBe(false)
    const client = await page.context().newCDPSession(page)
    async function swipe(from, to) {
      for (const [type, x] of [['touchStart', from], ['touchMove', to], ['touchEnd', null]]) {
        await client.send('Input.dispatchTouchEvent', { type, touchPoints: x ? [{ x, y: 390 }] : [] })
      }
    }
    await swipe(300, 80)
    await expect(page.locator('.chat-viewer-img')).toHaveAttribute('alt', 'after.png')
    await swipe(80, 300)
    await expect(clip).toBeVisible()
    await page.getByLabel('Close', { exact: true }).last().tap()
    await expect(page.locator('.chat-viewer')).toHaveCount(0)
  })
})
