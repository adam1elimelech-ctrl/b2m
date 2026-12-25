-- second batch of topic photos (AI made)
update civic_items set image_url = '/assets/topics/ai-' || id || '.jpg'
where kind = 'news' and image_url is null and id in (6509, 6508, 6506, 6504, 6503);
