// Частина посилання після #. Зіпсованого не пропускає.
export function inviteOf (link: string): string {
  const invite = link.trim().replace(/^[^#]*#/, '')
  // Саме посилання в помилці не показуємо: журнал збірки відкритий.
  if (!/^hfspace1\.[\w-]+$/.test(invite)) throw new Error('FIRST_SITE_LINK is not a site link')
  return invite
}

// Коротка адреса сайту: сторінка, яка одразу переходить на повне посилання. Воно містить
// адреси хостів, тому лежить у секреті GitHub Actions, а не в репозиторії (D-39).
export function shortPage (link: string): string {
  const invite = inviteOf(link)
  return `<!doctype html>
<html lang="uk">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<meta name="referrer" content="no-referrer">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'">
<meta http-equiv="refresh" content="0; url=./site.html#${invite}">
<title>Сайт у мережі Holdfast</title>
<p>Відкриваю сайт… <a href="./site.html#${invite}">Відкрити самому</a></p>
</html>
`
}
